package analytics

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/apubd24/racetalk/backend/internal/httpx"
)

type Handler struct{ S *Service }

func (h *Handler) Routes(mux *http.ServeMux, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /admin/v1/clickhouse/connections", admin(httpx.H(h.list)))
	mux.Handle("POST /admin/v1/clickhouse/connections", admin(httpx.H(h.create)))
	mux.Handle("PATCH /admin/v1/clickhouse/connections/{id}", admin(httpx.H(h.update)))
	mux.Handle("DELETE /admin/v1/clickhouse/connections/{id}", admin(httpx.H(h.remove)))
	mux.Handle("POST /admin/v1/clickhouse/connections/{id}/test", admin(httpx.H(h.test)))
	mux.Handle("POST /admin/v1/clickhouse/connections/{id}/schema", admin(httpx.H(h.schema)))
	mux.Handle("GET /admin/v1/clickhouse/connections/{id}/ddl", admin(httpx.H(h.ddl)))
	mux.Handle("GET /admin/v1/analytics/reports/{report}", admin(httpx.H(h.report)))
}

func (h *Handler) audit(r *http.Request, action, target string) {
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	h.S.D.DB.Exec(r.Context(), `INSERT INTO audit_log(actor_id,action,target,ip) VALUES ($1,$2,$3,$4)`, actor, action, target, httpx.ClientIP(r))
}

type connIn struct {
	Name          *string   `json:"name"`
	URLs          *[]string `json:"urls"`
	Database      *string   `json:"database"`
	Username      *string   `json:"username"`
	Password      *string   `json:"password"`
	Cluster       *string   `json:"cluster"`
	ExportEnabled *bool     `json:"export_enabled"`
	Streams       *[]string `json:"streams"`
}

func (in *connIn) validate(create bool) error {
	if create && (in.Name == nil || *in.Name == "" || in.URLs == nil) {
		return httpx.BadRequest("name and at least one URL are required")
	}
	if in.URLs != nil {
		var clean []string
		for _, u := range *in.URLs {
			u = strings.TrimRight(strings.TrimSpace(u), "/")
			if u == "" {
				continue
			}
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				return httpx.BadRequest("URLs must look like http://10.30.0.50:8123 or https://ch.example.com:8443")
			}
			clean = append(clean, u)
		}
		if len(clean) == 0 {
			return httpx.BadRequest("at least one URL is required")
		}
		in.URLs = &clean
	}
	if in.Database != nil && !ValidIdent(*in.Database) {
		return httpx.BadRequest("database name may use letters, digits and _ only")
	}
	if in.Cluster != nil && *in.Cluster != "" && !ValidIdent(*in.Cluster) {
		return httpx.BadRequest("cluster name may use letters, digits and _ only")
	}
	if in.Streams != nil {
		for _, s := range *in.Streams {
			ok := false
			for _, x := range Streams {
				ok = ok || x == s
			}
			if !ok {
				return httpx.BadRequest("unknown stream " + s)
			}
		}
	}
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.List(r.Context())
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"connections": c, "streams": Streams})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in connIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(true); err != nil {
		return err
	}
	var pass []byte
	if in.Password != nil && *in.Password != "" {
		pass = h.S.D.Sealer.Seal(*in.Password)
	}
	var id string
	err := h.S.D.DB.QueryRow(r.Context(), `INSERT INTO clickhouse_connections(name,urls,database,username,password,cluster,streams)
		VALUES ($1,$2,coalesce($3,'racetalk'),coalesce($4,'default'),$5,coalesce($6,''),coalesce($7,ARRAY['cdrs','ai_sessions','node_metrics'])) RETURNING id`,
		*in.Name, *in.URLs, in.Database, in.Username, pass, in.Cluster, in.Streams).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "unique") {
			return httpx.Conflict("a connection with this name already exists")
		}
		return err
	}
	h.audit(r, "clickhouse.connection.create", *in.Name)
	c, _ := h.S.Get(r.Context(), id)
	v, terr := h.S.Test(r.Context(), c)
	out := map[string]any{"id": id, "ok": terr == nil, "version": v}
	if terr != nil {
		out["error"] = terr.Error()
	}
	httpx.JSON(w, 201, out)
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in connIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(false); err != nil {
		return err
	}
	c, err := h.S.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if in.ExportEnabled != nil && *in.ExportEnabled && !c.SchemaReady {
		return httpx.Unprocessable("schema_missing", "create the tables first (Create tables button)")
	}
	var pass []byte
	if in.Password != nil && *in.Password != "" {
		pass = h.S.D.Sealer.Seal(*in.Password)
	}
	// changing where or what the tables are means they must be created again
	resetSchema := (in.Database != nil && *in.Database != c.Database) || (in.Cluster != nil && *in.Cluster != c.Cluster)
	_, err = h.S.D.DB.Exec(r.Context(), `UPDATE clickhouse_connections SET name=coalesce($2,name), urls=coalesce($3,urls),
		database=coalesce($4,database), username=coalesce($5,username), password=coalesce($6,password), cluster=coalesce($7,cluster),
		export_enabled=CASE WHEN $10 THEN false ELSE coalesce($8,export_enabled) END, streams=coalesce($9,streams),
		schema_ready=CASE WHEN $10 THEN false ELSE schema_ready END WHERE id=$1`,
		c.ID, in.Name, in.URLs, in.Database, in.Username, pass, in.Cluster, in.ExportEnabled, in.Streams, resetSchema)
	if err != nil {
		return err
	}
	h.audit(r, "clickhouse.connection.update", c.ID)
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	if _, err := h.S.D.DB.Exec(r.Context(), `DELETE FROM clickhouse_connections WHERE id=$1`, r.PathValue("id")); err != nil {
		return err
	}
	h.audit(r, "clickhouse.connection.delete", r.PathValue("id"))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	v, terr := h.S.Test(r.Context(), c)
	out := map[string]any{"ok": terr == nil, "version": v}
	if terr != nil {
		out["error"] = terr.Error()
	}
	httpx.JSON(w, 200, out)
	return nil
}

func (h *Handler) schema(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := h.S.InitSchema(ctx, c); err != nil {
		return httpx.Unprocessable("schema_failed", err.Error())
	}
	h.audit(r, "clickhouse.schema.create", c.Name)
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ddl shows the statements, for operators who prefer to run them themselves.
func (h *Handler) ddl(w http.ResponseWriter, r *http.Request) error {
	c, err := h.S.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"statements": SchemaDDL(c.Database, c.Cluster)})
	return nil
}

// Reports are fixed queries (no free-form SQL from the browser).
var reports = map[string]struct{ ch, pg string }{
	"calls_per_day": {
		ch: `SELECT toDate(started_at) AS day, count() AS calls, countIf(billsec > 0) AS answered, round(sum(billsec)/60) AS minutes,
			sum(cost_minor) AS revenue_minor FROM rt_cdrs FINAL WHERE started_at > now() - INTERVAL 30 DAY GROUP BY day ORDER BY day`,
		pg: `SELECT started_at::date AS day, count(*) AS calls, count(*) FILTER (WHERE billsec > 0) AS answered, round(sum(billsec)/60.0) AS minutes,
			sum(cost_minor) AS revenue_minor FROM cdrs WHERE started_at > now() - interval '30 days' GROUP BY 1 ORDER BY 1`},
	"module_mix": {
		ch: `SELECT module, count() AS calls, round(sum(billsec)/60) AS minutes FROM rt_cdrs FINAL WHERE started_at > now() - INTERVAL 30 DAY GROUP BY module ORDER BY calls DESC`,
		pg: `SELECT module, count(*) AS calls, round(sum(billsec)/60.0) AS minutes FROM cdrs WHERE started_at > now() - interval '30 days' GROUP BY 1 ORDER BY 2 DESC`},
	"top_tenants": {
		ch: `SELECT tenant_id, round(sum(billsec)/60) AS minutes, sum(cost_minor) AS revenue_minor FROM rt_cdrs FINAL WHERE started_at > now() - INTERVAL 30 DAY GROUP BY tenant_id ORDER BY minutes DESC LIMIT 20`,
		pg: `SELECT tenant_id::text, round(sum(billsec)/60.0) AS minutes, sum(cost_minor) AS revenue_minor FROM cdrs WHERE started_at > now() - interval '30 days' GROUP BY 1 ORDER BY 2 DESC LIMIT 20`},
	"node_load": {
		ch: `SELECT node, toStartOfHour(at) AS hour, max(channels) AS peak_channels, round(avg(latency_ms)) AS avg_latency_ms FROM rt_node_metrics WHERE at > now() - INTERVAL 1 DAY GROUP BY node, hour ORDER BY hour, node`,
		pg: `SELECT n.name AS node, date_trunc('hour', m.at) AS hour, max(m.channels) AS peak_channels, round(avg(m.latency_ms)) AS avg_latency_ms
			FROM node_metrics m JOIN media_nodes n ON n.id=m.node_id WHERE m.at > now() - interval '1 day' GROUP BY 1,2 ORDER BY 2,1`},
	"ai_quality": {
		ch: `SELECT toDate(created_at) AS day, count() AS sessions, round(avg(turns),1) AS avg_turns, sum(barge_ins) AS barge_ins,
			countIf(status = 'transferred') AS transferred, round(avg(llm_ms / greatest(turns,1))) AS avg_llm_ms FROM rt_ai_sessions FINAL
			WHERE created_at > now() - INTERVAL 30 DAY GROUP BY day ORDER BY day`,
		pg: `SELECT created_at::date AS day, count(*) AS sessions, round(avg(jsonb_array_length(turns)),1) AS avg_turns, sum(barge_ins) AS barge_ins,
			count(*) FILTER (WHERE status='transferred') AS transferred, round(avg(llm_ms_total / greatest(jsonb_array_length(turns),1))) AS avg_llm_ms
			FROM ai_call_sessions WHERE created_at > now() - interval '30 days' GROUP BY 1 ORDER BY 1`},
}

func (h *Handler) report(w http.ResponseWriter, r *http.Request) error {
	rep, ok := reports[r.PathValue("report")]
	if !ok {
		return httpx.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if c := h.S.Primary(ctx); c != nil && r.URL.Query().Get("source") != "postgres" {
		rows, err := h.S.Client(c).Rows(ctx, rep.ch)
		if err == nil {
			httpx.JSON(w, 200, map[string]any{"source": "clickhouse:" + c.Name, "rows": rows})
			return nil
		}
		// fall through to PostgreSQL so the console keeps working; say why
		w.Header().Set("X-RT-ClickHouse-Error", strings.ReplaceAll(err.Error(), "\n", " "))
	}
	rows, err := h.S.D.DB.Query(ctx, rep.pg)
	if err != nil {
		return err
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	out := []map[string]any{}
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return err
		}
		m := map[string]any{}
		for i, f := range fields {
			m[string(f.Name)] = vals[i]
		}
		out = append(out, m)
	}
	httpx.JSON(w, 200, map[string]any{"source": "postgres", "rows": out})
	return nil
}
