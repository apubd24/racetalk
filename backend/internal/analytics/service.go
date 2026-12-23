package analytics

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

var Streams = []string{"cdrs", "ai_sessions", "node_metrics"}

type Connection struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	URLs          []string   `json:"urls"`
	Database      string     `json:"database"`
	Username      string     `json:"username"`
	PasswordSet   bool       `json:"password_set"`
	Cluster       string     `json:"cluster"`
	ExportEnabled bool       `json:"export_enabled"`
	Streams       []string   `json:"streams"`
	Status        string     `json:"status"`
	ServerVersion string     `json:"server_version"`
	LastError     string     `json:"last_error"`
	LastTestAt    *time.Time `json:"last_test_at"`
	SchemaReady   bool       `json:"schema_ready"`
	Cursors       []Cursor   `json:"cursors"`

	password []byte
}

type Cursor struct {
	Stream    string     `json:"stream"`
	LastAt    time.Time  `json:"last_at"`
	Exported  int64      `json:"exported"`
	LastRunAt *time.Time `json:"last_run_at"`
	LastError string     `json:"last_error"`
}

type Service struct {
	D    *app.Deps
	HTTP *http.Client
}

const cols = `id,name,urls,database,username,password,cluster,export_enabled,streams,status,server_version,last_error,last_test_at,schema_ready`

func scan(row pgx.Row, c *Connection) error {
	err := row.Scan(&c.ID, &c.Name, &c.URLs, &c.Database, &c.Username, &c.password, &c.Cluster, &c.ExportEnabled, &c.Streams,
		&c.Status, &c.ServerVersion, &c.LastError, &c.LastTestAt, &c.SchemaReady)
	c.PasswordSet = len(c.password) > 0
	return err
}

func (s *Service) Get(ctx context.Context, id string) (*Connection, error) {
	var c Connection
	if err := scan(s.D.DB.QueryRow(ctx, `SELECT `+cols+` FROM clickhouse_connections WHERE id=$1`, id), &c); err != nil {
		return nil, httpx.ErrNotFound
	}
	return &c, nil
}

func (s *Service) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.D.DB.Query(ctx, `SELECT `+cols+` FROM clickhouse_connections ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []Connection
	for rows.Next() {
		var c Connection
		if err := scan(rows, &c); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	for i := range out {
		cr, err := s.D.DB.Query(ctx, `SELECT stream,last_at,exported,last_run_at,last_error FROM analytics_cursors WHERE connection_id=$1 ORDER BY stream`, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Cursors = []Cursor{}
		for cr.Next() {
			var c Cursor
			cr.Scan(&c.Stream, &c.LastAt, &c.Exported, &c.LastRunAt, &c.LastError)
			out[i].Cursors = append(out[i].Cursors, c)
		}
		cr.Close()
	}
	if out == nil {
		out = []Connection{}
	}
	return out, nil
}

func (s *Service) Client(c *Connection) *Client {
	pass := ""
	if len(c.password) > 0 {
		pass, _ = s.D.Sealer.Open(c.password)
	}
	return &Client{URLs: c.URLs, Database: c.Database, User: c.Username, Password: pass, HTTP: s.HTTP}
}

// Test checks the connection and stores the result.
func (s *Service) Test(ctx context.Context, c *Connection) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	v, err := s.Client(c).Version(ctx)
	st, msg := "ok", ""
	if err != nil {
		st, msg = "error", err.Error()
	}
	s.D.DB.Exec(context.Background(), `UPDATE clickhouse_connections SET status=$2, last_error=$3, server_version=CASE WHEN $4='' THEN server_version ELSE $4 END,
		last_test_at=now() WHERE id=$1`, c.ID, st, msg, v)
	return v, err
}

// InitSchema creates the database and tables (idempotent).
func (s *Service) InitSchema(ctx context.Context, c *Connection) error {
	cl := s.Client(c)
	for _, ddl := range SchemaDDL(c.Database, c.Cluster) {
		if _, err := cl.Do(ctx, ddl, nil, false); err != nil {
			s.D.DB.Exec(ctx, `UPDATE clickhouse_connections SET last_error=$2 WHERE id=$1`, c.ID, err.Error())
			return err
		}
	}
	_, err := s.D.DB.Exec(ctx, `UPDATE clickhouse_connections SET schema_ready=true, last_error='' WHERE id=$1`, c.ID)
	return err
}

// Primary returns the first ready connection (used for reports), or nil.
func (s *Service) Primary(ctx context.Context) *Connection {
	var c Connection
	if err := scan(s.D.DB.QueryRow(ctx, `SELECT `+cols+` FROM clickhouse_connections WHERE status='ok' AND schema_ready ORDER BY created_at LIMIT 1`), &c); err != nil {
		return nil
	}
	return &c
}

// ---------------------------------------------------------------- exporter

const batch = 5000

// ExportOnce pushes new rows of every enabled stream to every enabled connection.
func (s *Service) ExportOnce(ctx context.Context) error {
	rows, err := s.D.DB.Query(ctx, `SELECT `+cols+` FROM clickhouse_connections WHERE export_enabled AND schema_ready`)
	if err != nil {
		return err
	}
	var conns []Connection
	for rows.Next() {
		var c Connection
		if err := scan(rows, &c); err == nil {
			conns = append(conns, c)
		}
	}
	rows.Close()
	for _, c := range conns {
		for _, st := range c.Streams {
			n, err := s.exportStream(ctx, &c, st)
			msg := ""
			if err != nil {
				msg = err.Error()
				slog.Warn("clickhouse export", "connection", c.Name, "stream", st, "err", err)
			}
			s.D.DB.Exec(ctx, `INSERT INTO analytics_cursors(connection_id,stream,exported,last_run_at,last_error) VALUES ($1,$2,$3,now(),$4)
				ON CONFLICT (connection_id,stream) DO UPDATE SET exported=analytics_cursors.exported+$3, last_run_at=now(), last_error=$4`,
				c.ID, st, n, msg)
		}
	}
	return nil
}

func (s *Service) cursor(ctx context.Context, connID, stream string) (time.Time, string) {
	at, id := time.Unix(0, 0).UTC(), ""
	s.D.DB.QueryRow(ctx, `SELECT last_at, last_id FROM analytics_cursors WHERE connection_id=$1 AND stream=$2`, connID, stream).Scan(&at, &id)
	return at, id
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000") }

func tsp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

func (s *Service) exportStream(ctx context.Context, c *Connection, stream string) (int, error) {
	at, id := s.cursor(ctx, c.ID, stream)
	var q, table string
	switch stream {
	case "cdrs":
		table = "rt_cdrs"
		q = `SELECT created_at, id::text, call_id, tenant_id::text, module, direction, src, dst, started_at, answered_at, ended_at, billsec,
			disposition, coalesce(rate_prefix,''), cost_minor, bundle_seconds, ai_seconds
			FROM cdrs WHERE (created_at, id::text) > ($1, $2) ORDER BY created_at, id::text LIMIT ` + itoa(batch)
	case "ai_sessions":
		table = "rt_ai_sessions"
		q = `SELECT ended_at, id::text, tenant_id::text, agent_id::text, created_at, status, end_reason, language,
			jsonb_array_length(turns), barge_ins, stt_ms_total, llm_ms_total, tts_ms_total
			FROM ai_call_sessions WHERE ended_at IS NOT NULL AND (ended_at, id::text) > ($1, $2) ORDER BY ended_at, id::text LIMIT ` + itoa(batch)
	case "node_metrics":
		table = "rt_node_metrics"
		q = `SELECT m.at, m.node_id::text, n.name, m.channels, m.healthy, m.latency_ms FROM node_metrics m JOIN media_nodes n ON n.id=m.node_id
			WHERE (m.at, m.node_id::text) > ($1, $2) ORDER BY m.at, m.node_id::text LIMIT ` + itoa(batch)
	default:
		return 0, nil
	}
	rows, err := s.D.DB.Query(ctx, q, at, id)
	if err != nil {
		return 0, err
	}
	now := ts(time.Now())
	var out []map[string]any
	var lastAt time.Time
	var lastID string
	for rows.Next() {
		switch stream {
		case "cdrs":
			var r struct {
				created, started, ended              time.Time
				answered                             *time.Time
				id, call, tenant, mod, dir, src, dst string
				disp, prefix                         string
				billsec, bundle, aisec               int
				cost                                 int64
			}
			if err := rows.Scan(&r.created, &r.id, &r.call, &r.tenant, &r.mod, &r.dir, &r.src, &r.dst, &r.started, &r.answered, &r.ended,
				&r.billsec, &r.disp, &r.prefix, &r.cost, &r.bundle, &r.aisec); err != nil {
				rows.Close()
				return 0, err
			}
			lastAt, lastID = r.created, r.id
			out = append(out, map[string]any{"call_id": r.call, "tenant_id": r.tenant, "module": r.mod, "direction": r.dir, "src": r.src,
				"dst": r.dst, "started_at": ts(r.started), "answered_at": tsp(r.answered), "ended_at": ts(r.ended), "billsec": r.billsec,
				"disposition": r.disp, "rate_prefix": r.prefix, "cost_minor": r.cost, "bundle_seconds": r.bundle, "ai_seconds": r.aisec,
				"exported_at": now})
		case "ai_sessions":
			var ended, created time.Time
			var sid, tenant, agent, status, reason, lang string
			var turns, barge, stt, llm, tts int
			if err := rows.Scan(&ended, &sid, &tenant, &agent, &created, &status, &reason, &lang, &turns, &barge, &stt, &llm, &tts); err != nil {
				rows.Close()
				return 0, err
			}
			lastAt, lastID = ended, sid
			out = append(out, map[string]any{"session_id": sid, "tenant_id": tenant, "agent_id": agent, "created_at": ts(created),
				"ended_at": ts(ended), "status": status, "end_reason": reason, "language": lang, "turns": turns, "barge_ins": barge,
				"stt_ms": stt, "llm_ms": llm, "tts_ms": tts, "exported_at": now})
		case "node_metrics":
			var mat time.Time
			var nid, name string
			var ch, lat int
			var healthy bool
			if err := rows.Scan(&mat, &nid, &name, &ch, &healthy, &lat); err != nil {
				rows.Close()
				return 0, err
			}
			lastAt, lastID = mat, nid
			h := 0
			if healthy {
				h = 1
			}
			out = append(out, map[string]any{"node": name, "at": ts(mat), "channels": ch, "healthy": h, "latency_ms": lat})
		}
	}
	rows.Close()
	if len(out) == 0 {
		return 0, nil
	}
	ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := s.Client(c).Insert(ictx, table, out); err != nil {
		return 0, err
	}
	_, err = s.D.DB.Exec(ctx, `INSERT INTO analytics_cursors(connection_id,stream,last_at,last_id) VALUES ($1,$2,$3,$4)
		ON CONFLICT (connection_id,stream) DO UPDATE SET last_at=$3, last_id=$4`, c.ID, stream, lastAt, lastID)
	return len(out), err
}

func itoa(n int) string { return strconv.Itoa(n) }

// Run exports every 30 seconds.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if err := s.ExportOnce(ctx); err != nil {
			slog.Error("clickhouse exporter", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
