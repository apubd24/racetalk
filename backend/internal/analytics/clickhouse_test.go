package analytics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientFailoverAndInsert(t *testing.T) {
	var got []string
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") != "rt" || r.Header.Get("X-ClickHouse-Key") != "pw" {
			w.WriteHeader(516)
			return
		}
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query().Get("query")
		got = append(got, q+"|"+r.URL.Query().Get("database")+"|"+string(body))
		if strings.Contains(string(body), "version()") {
			io.WriteString(w, "24.8.1.1\n")
		}
	}))
	defer ok.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer down.Close()

	c := &Client{URLs: []string{down.URL, ok.URL}, Database: "racetalk", User: "rt", Password: "pw"}
	v, err := c.Version(context.Background())
	if err != nil || v != "24.8.1.1" {
		t.Fatalf("version via failover: %q %v", v, err)
	}
	err = c.Insert(context.Background(), "rt_cdrs", []map[string]any{{"call_id": "a"}, {"call_id": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	last := got[len(got)-1]
	if !strings.HasPrefix(last, "INSERT INTO rt_cdrs FORMAT JSONEachRow|racetalk|") || strings.Count(last, "call_id") != 2 {
		t.Fatalf("bad insert request: %q", last)
	}
}

func TestQueryErrorDoesNotFailover(t *testing.T) {
	calls := 0
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(400)
		io.WriteString(w, "Code: 62. DB::Exception: Syntax error")
	}))
	defer bad.Close()
	c := &Client{URLs: []string{bad.URL, bad.URL}}
	if _, err := c.Do(context.Background(), "SELEC 1", nil, false); err == nil || calls != 1 || !strings.Contains(err.Error(), "Syntax error") {
		t.Fatalf("expected one call and the ClickHouse error, got calls=%d err=%v", calls, err)
	}
}

func TestSchemaDDL(t *testing.T) {
	single := SchemaDDL("racetalk", "")
	if len(single) != 4 || !strings.Contains(single[1], "ReplacingMergeTree(exported_at)") || strings.Contains(single[1], "ON CLUSTER") {
		t.Fatalf("single node DDL wrong: %v", single[1])
	}
	cl := SchemaDDL("racetalk", "rt_cluster")
	if len(cl) != 7 {
		t.Fatalf("cluster DDL should have db + 3x(local+distributed), got %d", len(cl))
	}
	if !strings.Contains(cl[1], "ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/racetalk/rt_cdrs_local', '{replica}', exported_at)") ||
		!strings.Contains(cl[2], "Distributed(rt_cluster, racetalk, rt_cdrs_local, cityHash64(tenant_id))") {
		t.Fatalf("cluster DDL wrong:\n%s\n%s", cl[1], cl[2])
	}
	if ValidIdent("x; DROP") || !ValidIdent("rt_cluster") {
		t.Fatal("identifier validation wrong")
	}
}
