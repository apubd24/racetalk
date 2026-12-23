package cluster

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Handler struct {
	S     *Service
	Token string // RT_INTERNAL_TOKEN shared with Kamailio / Asterisk
}

func (h *Handler) Routes(mux *http.ServeMux, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /admin/v1/cluster/nodes", admin(httpx.H(h.listNodes)))
	mux.Handle("POST /admin/v1/cluster/nodes", admin(httpx.H(h.createNode)))
	mux.Handle("PATCH /admin/v1/cluster/nodes/{id}", admin(httpx.H(h.updateNode)))
	mux.Handle("DELETE /admin/v1/cluster/nodes/{id}", admin(httpx.H(h.deleteNode)))
	mux.Handle("POST /admin/v1/cluster/nodes/{id}/state", admin(httpx.H(h.setState)))
	mux.Handle("POST /admin/v1/cluster/nodes/{id}/check", admin(httpx.H(h.checkNode)))
	mux.Handle("GET /admin/v1/cluster/policies", admin(httpx.H(h.listPolicies)))
	mux.Handle("PUT /admin/v1/cluster/policies/{pool}", admin(httpx.H(h.updatePolicy)))
	mux.Handle("GET /admin/v1/cluster/monitor", admin(httpx.H(h.monitor)))
	mux.Handle("GET /admin/v1/cluster/simulate", admin(httpx.H(h.simulate)))

	mux.HandleFunc("GET /internal/v1/route/select", h.guard(h.selectRoute))
}

func (h *Handler) guard(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return httpx.H(func(w http.ResponseWriter, r *http.Request) error {
		tok := r.Header.Get("X-Internal-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if h.Token == "" || !security.ConstantTimeEqual(tok, h.Token) {
			return httpx.ErrUnauthorized
		}
		return fn(w, r)
	})
}

func validPool(p string) bool {
	for _, x := range Pools {
		if x == p {
			return true
		}
	}
	return false
}

func validAlg(a string) bool {
	for _, x := range Algorithms {
		if x == a {
			return true
		}
	}
	return false
}

type nodeIn struct {
	Name        *string   `json:"name"`
	Site        *string   `json:"site"`
	Pools       *[]string `json:"pools"`
	SIPURI      *string   `json:"sip_uri"`
	ARIURL      *string   `json:"ari_url"`
	ARIUser     *string   `json:"ari_user"`
	ARIPassword *string   `json:"ari_password"`
	Weight      *int      `json:"weight"`
	Priority    *int      `json:"priority"`
	MaxChannels *int      `json:"max_channels"`
}

func (in *nodeIn) validate(create bool) error {
	if create && (in.Name == nil || in.SIPURI == nil || in.Pools == nil) {
		return httpx.BadRequest("name, sip_uri and pools are required")
	}
	if in.Name != nil && (len(*in.Name) < 2 || len(*in.Name) > 40) {
		return httpx.BadRequest("name must be 2 to 40 characters")
	}
	if in.SIPURI != nil && !strings.HasPrefix(*in.SIPURI, "sip:") {
		return httpx.BadRequest("sip_uri must look like sip:10.20.0.21:5060")
	}
	if in.ARIURL != nil && *in.ARIURL != "" && !strings.HasPrefix(*in.ARIURL, "http") {
		return httpx.BadRequest("ari_url must look like http://10.20.0.21:8088")
	}
	if in.Pools != nil {
		if len(*in.Pools) == 0 {
			return httpx.BadRequest("choose at least one pool")
		}
		for _, p := range *in.Pools {
			if !validPool(p) {
				return httpx.BadRequest("unknown pool " + p)
			}
		}
	}
	if in.Weight != nil && (*in.Weight < 1 || *in.Weight > 1000) {
		return httpx.BadRequest("weight must be 1 to 1000")
	}
	if in.Priority != nil && (*in.Priority < 1 || *in.Priority > 99) {
		return httpx.BadRequest("priority must be 1 to 99")
	}
	if in.MaxChannels != nil && *in.MaxChannels < 1 {
		return httpx.BadRequest("max_channels must be positive")
	}
	return nil
}

func (h *Handler) audit(r *http.Request, action, target string) {
	p := httpx.PrincipalFrom(r.Context())
	var actor *string
	if p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	h.S.D.DB.Exec(r.Context(), `INSERT INTO audit_log(actor_id,action,target,ip) VALUES ($1,$2,$3,$4)`, actor, action, target, httpx.ClientIP(r))
}

func (h *Handler) changed(ctx context.Context) {
	h.S.Invalidate()
	h.S.SyncDispatcher(ctx)
}

func (h *Handler) listNodes(w http.ResponseWriter, r *http.Request) error {
	n, err := h.S.loadNodes(r.Context())
	if err != nil {
		return err
	}
	if n == nil {
		n = []Node{}
	}
	httpx.JSON(w, 200, map[string]any{"nodes": n})
	return nil
}

func (h *Handler) createNode(w http.ResponseWriter, r *http.Request) error {
	var in nodeIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(true); err != nil {
		return err
	}
	def := func(p *string, d string) string {
		if p == nil {
			return d
		}
		return *p
	}
	defi := func(p *int, d int) int {
		if p == nil {
			return d
		}
		return *p
	}
	var secret []byte
	if in.ARIPassword != nil && *in.ARIPassword != "" {
		secret = h.S.D.Sealer.Seal(*in.ARIPassword)
	}
	var id string
	err := h.S.D.DB.QueryRow(r.Context(), `INSERT INTO media_nodes(name,site,pools,sip_uri,ari_url,ari_user,ari_secret,weight,priority,max_channels)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		*in.Name, def(in.Site, "dc1"), *in.Pools, *in.SIPURI, def(in.ARIURL, ""), def(in.ARIUser, ""), secret,
		defi(in.Weight, 100), defi(in.Priority, 1), defi(in.MaxChannels, 500)).Scan(&id)
	if err != nil {
		if strings.Contains(err.Error(), "unique") {
			return httpx.Conflict("a node with this name already exists")
		}
		return err
	}
	h.audit(r, "cluster.node.create", *in.Name)
	h.changed(r.Context())
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) updateNode(w http.ResponseWriter, r *http.Request) error {
	var in nodeIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(false); err != nil {
		return err
	}
	var secret []byte
	setSecret := false
	if in.ARIPassword != nil {
		setSecret = true
		if *in.ARIPassword != "" {
			secret = h.S.D.Sealer.Seal(*in.ARIPassword)
		}
	}
	tag, err := h.S.D.DB.Exec(r.Context(), `UPDATE media_nodes SET
		name=coalesce($2,name), site=coalesce($3,site), pools=coalesce($4,pools), sip_uri=coalesce($5,sip_uri),
		ari_url=coalesce($6,ari_url), ari_user=coalesce($7,ari_user), ari_secret=CASE WHEN $8 THEN $9 ELSE ari_secret END,
		weight=coalesce($10,weight), priority=coalesce($11,priority), max_channels=coalesce($12,max_channels), updated_at=now()
		WHERE id=$1`, r.PathValue("id"), in.Name, in.Site, in.Pools, in.SIPURI, in.ARIURL, in.ARIUser, setSecret, secret,
		in.Weight, in.Priority, in.MaxChannels)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	h.audit(r, "cluster.node.update", r.PathValue("id"))
	h.changed(r.Context())
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) deleteNode(w http.ResponseWriter, r *http.Request) error {
	tag, err := h.S.D.DB.Exec(r.Context(), `DELETE FROM media_nodes WHERE id=$1 AND state='disabled'`, r.PathValue("id"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Conflict("disable the node before deleting it")
	}
	h.audit(r, "cluster.node.delete", r.PathValue("id"))
	h.changed(r.Context())
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// setState: active (takes calls) | draining (no new calls, current calls finish) | disabled (not monitored).
func (h *Handler) setState(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		State string `json:"state"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if in.State != "active" && in.State != "draining" && in.State != "disabled" {
		return httpx.BadRequest("state must be active, draining or disabled")
	}
	tag, err := h.S.D.DB.Exec(r.Context(), `UPDATE media_nodes SET state=$2, updated_at=now() WHERE id=$1`, r.PathValue("id"), in.State)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	h.audit(r, "cluster.node."+in.State, r.PathValue("id"))
	h.changed(r.Context())
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) checkNode(w http.ResponseWriter, r *http.Request) error {
	nodes, err := h.S.loadNodes(r.Context())
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if n.ID == r.PathValue("id") {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			p := h.S.Check(ctx, n)
			if h.S.record(r.Context(), n, p) {
				h.changed(r.Context())
			}
			h.S.Invalidate()
			httpx.JSON(w, 200, map[string]any{"ok": p.ok, "reason": p.reason, "channels": p.channels, "version": p.version,
				"latency_ms": p.latency.Milliseconds()})
			return nil
		}
	}
	return httpx.ErrNotFound
}

func (h *Handler) listPolicies(w http.ResponseWriter, r *http.Request) error {
	p, err := h.S.loadPolicies(r.Context())
	if err != nil {
		return err
	}
	out := []Policy{}
	for _, pool := range Pools {
		if x, ok := p[pool]; ok {
			out = append(out, x)
		}
	}
	httpx.JSON(w, 200, map[string]any{"policies": out, "algorithms": Algorithms})
	return nil
}

func (h *Handler) updatePolicy(w http.ResponseWriter, r *http.Request) error {
	pool := r.PathValue("pool")
	if !validPool(pool) {
		return httpx.ErrNotFound
	}
	var in Policy
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if !validAlg(in.Algorithm) {
		return httpx.BadRequest("algorithm must be one of " + strings.Join(Algorithms, ", "))
	}
	if in.HighWaterPct < 10 || in.HighWaterPct > 100 || in.ResumePct < 5 || in.ResumePct >= in.HighWaterPct {
		return httpx.BadRequest("high water must be 10-100 % and resume must be below it")
	}
	if in.MaxAttempts < 1 || in.MaxAttempts > 10 {
		return httpx.BadRequest("max attempts must be 1 to 10")
	}
	for _, c := range strings.Split(in.FailoverCodes, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(c)); err != nil || n < 400 || n > 699 {
			return httpx.BadRequest("failover codes must be SIP codes 400-699, comma separated")
		}
	}
	if in.FallbackPool != nil && (*in.FallbackPool == "" || *in.FallbackPool == pool) {
		in.FallbackPool = nil
	}
	if in.FallbackPool != nil && !validPool(*in.FallbackPool) {
		return httpx.BadRequest("unknown fallback pool")
	}
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	_, err := h.S.D.DB.Exec(r.Context(), `UPDATE distribution_policies SET algorithm=$2, sticky_tenant=$3, high_water_pct=$4, resume_pct=$5,
		max_attempts=$6, failover_codes=$7, fallback_pool=$8, updated_at=now(), updated_by=$9 WHERE pool=$1`,
		pool, in.Algorithm, in.StickyTenant, in.HighWaterPct, in.ResumePct, in.MaxAttempts, strings.ReplaceAll(in.FailoverCodes, " ", ""),
		in.FallbackPool, actor)
	if err != nil {
		return err
	}
	h.audit(r, "cluster.policy.update", pool+":"+in.Algorithm)
	h.changed(r.Context())
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// monitor: live node table, per-pool summary and the last hour of samples per node.
func (h *Handler) monitor(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	nodes, err := h.S.loadNodes(ctx)
	if err != nil {
		return err
	}
	pols, err := h.S.loadPolicies(ctx)
	if err != nil {
		return err
	}
	type poolSum struct {
		Pool      string `json:"pool"`
		Algorithm string `json:"algorithm"`
		Nodes     int    `json:"nodes"`
		Eligible  int    `json:"eligible"`
		Channels  int    `json:"channels"`
		Capacity  int    `json:"capacity"`
	}
	var sums []poolSum
	for _, p := range Pools {
		s := poolSum{Pool: p, Algorithm: pols[p].Algorithm}
		for _, n := range nodes {
			if !n.InPool(p) {
				continue
			}
			s.Nodes++
			if n.State == "active" && n.Healthy {
				s.Channels += n.ActiveChannels
				s.Capacity += n.MaxChannels
			}
		}
		s.Eligible = len(h.S.Sel.Clone().Eligible(pols[p], nodes))
		sums = append(sums, s)
	}
	for i := range nodes {
		nodes[i].Full = h.S.Sel.IsFull(nodes[i].ID)
	}
	type sample struct {
		At       time.Time `json:"at"`
		Channels int       `json:"channels"`
		Healthy  bool      `json:"healthy"`
	}
	series := map[string][]sample{}
	rows, err := h.S.D.DB.Query(ctx, `SELECT node_id, date_trunc('minute', at) m, max(channels), bool_and(healthy)
		FROM node_metrics WHERE at > now() - interval '60 minutes' GROUP BY 1,2 ORDER BY 2`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var s sample
		if err := rows.Scan(&id, &s.At, &s.Channels, &s.Healthy); err != nil {
			return err
		}
		series[id] = append(series[id], s)
	}
	if nodes == nil {
		nodes = []Node{}
	}
	httpx.JSON(w, 200, map[string]any{"nodes": nodes, "pools": sums, "series": series, "at": time.Now()})
	return nil
}

// simulate shows which node the next N calls would go to, without touching live counters.
func (h *Handler) simulate(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	pool := q.Get("pool")
	if !validPool(pool) {
		return httpx.BadRequest("unknown pool")
	}
	calls, _ := strconv.Atoi(q.Get("calls"))
	if calls <= 0 || calls > 200 {
		calls = 20
	}
	nodes, pols, err := h.S.snapshot(r.Context())
	if err != nil {
		return err
	}
	sel := h.S.Sel.Clone()
	counts := map[string]int{}
	var seq []string
	for i := 0; i < calls; i++ {
		key := q.Get("tenant")
		if key == "" && q.Get("spread") == "1" {
			key = "tenant-" + strconv.Itoa(i%7)
		}
		out := sel.Order(pols[pool], nodes, key)
		if len(out) == 0 {
			seq = append(seq, "-")
			continue
		}
		counts[out[0].Name]++
		seq = append(seq, out[0].Name)
	}
	httpx.JSON(w, 200, map[string]any{"pool": pool, "algorithm": pols[pool].Algorithm, "sequence": seq, "counts": counts})
	return nil
}

// selectRoute answers Kamailio for a new INVITE/REGISTER: a comma separated list of SIP URIs to
// try in order. Query: src=carrier|edge, ruri (dialled user), from (caller user), pool (optional).
// For carrier calls the DID decides the pool (AI agent -> ai, queue -> callcenter, else pbx);
// for extension calls the endpoint's tenant is the sticky key.
func (h *Handler) selectRoute(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	ctx := r.Context()
	pool := q.Get("pool")
	key := ""
	if q.Get("src") == "carrier" {
		did := billing.NormalizeBD(q.Get("ruri"))
		var tenantID, target string
		if err := h.S.D.DB.QueryRow(ctx, `SELECT x.tenant_id::text, coalesce(ir.target_type,'') FROM dids x
			LEFT JOIN inbound_routes ir ON ir.did_id=x.id
			WHERE x.status IN ('assigned','reserved') AND (x.number=$1 OR '88'||x.number=$1 OR x.number=$2) LIMIT 1`,
			did, strings.TrimPrefix(did, "88")).Scan(&tenantID, &target); err == nil {
			key = tenantID
			if pool == "" {
				switch target {
				case "ai_agent":
					pool = "ai"
				case "queue":
					pool = "callcenter"
				}
			}
		}
	} else if u := q.Get("from"); u != "" {
		h.S.D.DB.QueryRow(ctx, `SELECT coalesce(accountcode,'') FROM ps_endpoints WHERE id=$1`, u).Scan(&key)
	}
	if !validPool(pool) {
		pool = "pbx"
	}
	nodes, used, err := h.S.Route(ctx, pool, key)
	w.Header().Set("Content-Type", "text/plain")
	if err != nil {
		w.WriteHeader(503)
		return nil
	}
	uris := make([]string, len(nodes))
	for i, n := range nodes {
		uris[i] = n.SIPURI
	}
	w.Header().Set("X-RT-Pool", used)
	_, err = w.Write([]byte(strings.Join(uris, ",")))
	return err
}
