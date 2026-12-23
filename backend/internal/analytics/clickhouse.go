// Package analytics connects the operator's existing ClickHouse clusters (added in the Global Admin
// console), creates the raceTalk tables there and streams CDRs, AI sessions and media node metrics
// into them. Reports for the admin console run on ClickHouse when a connection is ready.
//
// It talks to ClickHouse over its HTTP interface (port 8123, or 8443 with TLS), so no driver or
// native-protocol port is needed. Several replica URLs can be given; they are tried in order.
package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Client is a minimal ClickHouse HTTP client with replica failover.
type Client struct {
	URLs     []string
	Database string
	User     string
	Password string
	HTTP     *http.Client
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// ValidIdent checks a database or cluster name before it is placed in DDL.
func ValidIdent(s string) bool { return identRe.MatchString(s) }

// Do runs one statement. When data is not nil the statement goes in the URL and data is the body
// (INSERT ... FORMAT JSONEachRow); otherwise the statement is the body.
func (c *Client) Do(ctx context.Context, query string, data []byte, useDB bool) ([]byte, error) {
	cl := c.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 30 * time.Second}
	}
	var last error = errors.New("no ClickHouse URL configured")
	for _, base := range c.URLs {
		q := url.Values{}
		if useDB && c.Database != "" {
			q.Set("database", c.Database)
		}
		body := []byte(query)
		if data != nil {
			q.Set("query", query)
			body = data
		}
		req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+"/?"+q.Encode(), bytes.NewReader(body))
		if err != nil {
			last = err
			continue
		}
		req.Header.Set("X-ClickHouse-User", c.User)
		req.Header.Set("X-ClickHouse-Key", c.Password)
		res, err := cl.Do(req)
		if err != nil {
			last = fmt.Errorf("%s: unreachable", base)
			continue
		}
		out, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		if res.StatusCode == 200 {
			return out, nil
		}
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		last = fmt.Errorf("ClickHouse %d: %s", res.StatusCode, msg)
		if res.StatusCode < 500 {
			return nil, last // a query error will fail on every replica
		}
	}
	return nil, last
}

// Version returns the server version (connection test).
func (c *Client) Version(ctx context.Context) (string, error) {
	out, err := c.Do(ctx, "SELECT version()", nil, false)
	return strings.TrimSpace(string(out)), err
}

// Rows runs a SELECT and decodes FORMAT JSONEachRow output.
func (c *Client) Rows(ctx context.Context, query string) ([]map[string]any, error) {
	out, err := c.Do(ctx, query+" FORMAT JSONEachRow", nil, true)
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		rows = append(rows, m)
	}
	return rows, nil
}

// Insert writes rows with FORMAT JSONEachRow.
func (c *Client) Insert(ctx context.Context, table string, rows []map[string]any) error {
	if len(rows) == 0 {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	_, err := c.Do(ctx, "INSERT INTO "+table+" FORMAT JSONEachRow", buf.Bytes(), true)
	return err
}

// table describes one raceTalk table in ClickHouse.
type table struct {
	name, columns, orderBy, partition, ttl string
	replacing                              bool
}

var tables = []table{
	{name: "rt_cdrs", replacing: true, partition: "toYYYYMM(started_at)", orderBy: "(tenant_id, started_at, call_id)", columns: `
		call_id String, tenant_id String, module LowCardinality(String), direction LowCardinality(String),
		src String, dst String, started_at DateTime64(3, 'UTC'), answered_at Nullable(DateTime64(3, 'UTC')),
		ended_at DateTime64(3, 'UTC'), billsec UInt32, disposition LowCardinality(String), rate_prefix String,
		cost_minor Int64, bundle_seconds UInt32, ai_seconds UInt32, exported_at DateTime64(3, 'UTC')`},
	{name: "rt_ai_sessions", replacing: true, partition: "toYYYYMM(created_at)", orderBy: "(tenant_id, created_at, session_id)", columns: `
		session_id String, tenant_id String, agent_id String, created_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'),
		status LowCardinality(String), end_reason String, language LowCardinality(String), turns UInt16, barge_ins UInt16,
		stt_ms UInt32, llm_ms UInt32, tts_ms UInt32, exported_at DateTime64(3, 'UTC')`},
	{name: "rt_node_metrics", partition: "toYYYYMM(at)", orderBy: "(node, at)", ttl: "toDateTime(at) + INTERVAL 180 DAY", columns: `
		node String, at DateTime64(3, 'UTC'), channels UInt32, healthy UInt8, latency_ms UInt32`},
}

// SchemaDDL returns the statements that create the raceTalk tables. With a cluster name the data
// goes into Replicated*MergeTree "_local" tables on every shard, behind a Distributed table.
func SchemaDDL(database, cluster string) []string {
	on := ""
	if cluster != "" {
		on = " ON CLUSTER " + cluster
	}
	out := []string{"CREATE DATABASE IF NOT EXISTS " + database + on}
	for _, t := range tables {
		engine := "MergeTree"
		if t.replacing {
			engine = "ReplacingMergeTree(exported_at)"
		}
		name := database + "." + t.name
		if cluster != "" {
			path := fmt.Sprintf("'/clickhouse/tables/{shard}/%s/%s_local', '{replica}'", database, t.name)
			engine = "ReplicatedMergeTree(" + path + ")"
			if t.replacing {
				engine = "ReplicatedReplacingMergeTree(" + path + ", exported_at)"
			}
			name += "_local"
		}
		ddl := "CREATE TABLE IF NOT EXISTS " + name + on + " (" + t.columns + "\n) ENGINE = " + engine +
			" PARTITION BY " + t.partition + " ORDER BY " + t.orderBy
		if t.ttl != "" {
			ddl += " TTL " + t.ttl
		}
		out = append(out, ddl)
		if cluster != "" {
			out = append(out, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s.%s%s AS %s ENGINE = Distributed(%s, %s, %s_local, cityHash64(%s))",
				database, t.name, on, name, cluster, database, t.name, strings.SplitN(strings.Trim(t.orderBy, "()"), ",", 2)[0]))
		}
	}
	return out
}
