package pbx

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/flow"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Handler struct{ D *app.Deps }

// Routes registers tenant APIs on mux; wrap must apply authentication.
func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/extensions", wrap(httpx.H(h.listExtensions)))
	mux.Handle("POST /api/v1/extensions", wrap(httpx.H(h.createExtension)))
	mux.Handle("PATCH /api/v1/extensions/{id}", wrap(httpx.H(h.updateExtension)))
	mux.Handle("DELETE /api/v1/extensions/{id}", wrap(httpx.H(h.deleteExtension)))
	mux.Handle("POST /api/v1/extensions/{id}/credentials", wrap(httpx.H(h.revealCredentials)))
	mux.Handle("POST /api/v1/extensions/{id}/rotate-secret", wrap(httpx.H(h.rotate)))
	mux.Handle("POST /api/v1/extensions/{id}/qr", wrap(httpx.H(h.qrToken)))
	mux.HandleFunc("POST /public/v1/devices/push", httpx.H(h.registerPush))
	mux.HandleFunc("POST /public/v1/provision/qr", httpx.H(h.redeemQR))

	mux.Handle("GET /api/v1/agents", wrap(httpx.H(h.listAgents)))
	mux.Handle("POST /api/v1/agents", wrap(httpx.H(h.createAgent)))
	mux.Handle("POST /api/v1/agents/{id}/state", wrap(httpx.H(h.agentState)))
	mux.Handle("GET /api/v1/queues", wrap(httpx.H(h.listQueues)))
	mux.Handle("POST /api/v1/queues", wrap(httpx.H(h.createQueue)))
	mux.Handle("PUT /api/v1/queues/{id}/members", wrap(httpx.H(h.queueMembers)))

	mux.Handle("GET /api/v1/flows", wrap(httpx.H(h.listFlows)))
	mux.Handle("POST /api/v1/flows", wrap(httpx.H(h.createFlow)))
	mux.Handle("PUT /api/v1/flows/{id}", wrap(httpx.H(h.updateFlow)))

	mux.Handle("GET /api/v1/numbers", wrap(httpx.H(h.listNumbers)))
	mux.Handle("PUT /api/v1/numbers/{id}/route", wrap(httpx.H(h.setRoute)))
	mux.Handle("GET /api/v1/cdrs", wrap(httpx.H(h.listCDRs)))
}

func list[T any](r *http.Request, q db.Querier, sql string, args []any, scan func(pgx.CollectableRow) (T, error)) ([]T, error) {
	rows, err := q.Query(r.Context(), sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scan)
	if out == nil {
		out = []T{}
	}
	return out, err
}

func (h *Handler) tenant(r *http.Request, roles ...string) (string, string, error) {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return "", "", err
	}
	if len(roles) > 0 {
		if err := httpx.RequireRole(r, roles...); err != nil {
			return "", "", err
		}
	}
	var slug string
	if err := h.D.DB.QueryRow(r.Context(), `SELECT slug FROM tenants WHERE id=$1`, t).Scan(&slug); err != nil {
		return "", "", httpx.ErrNotFound
	}
	return t, slug, nil
}

// ---------------------------------------------------------------- extensions

func (h *Handler) listExtensions(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT e.id,e.number,e.name,e.sip_username,e.voicemail,e.dnd,e.recording,e.forward_to,e.status,
		EXISTS(SELECT 1 FROM ps_contacts c WHERE c.endpoint=e.sip_username)
		FROM extensions e WHERE e.tenant_id=$1 AND e.status='active' ORDER BY e.number`, []any{t},
		func(row pgx.CollectableRow) (Extension, error) {
			var e Extension
			err := row.Scan(&e.ID, &e.Number, &e.Name, &e.SIPUsername, &e.Voicemail, &e.DND, &e.Recording, &e.ForwardTo, &e.Status, &e.Online)
			return e, err
		})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"extensions": out})
	return nil
}

func (h *Handler) createExtension(w http.ResponseWriter, r *http.Request) error {
	t, slug, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	var in struct {
		Number string `json:"number"`
		Name   string `json:"name"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var e *Extension
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var err error
		e, _, err = CreateExtension(r.Context(), tx, h.D.Sealer, t, slug, in.Number, in.Name)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, e)
	return nil
}

func (h *Handler) updateExtension(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin", "pbx_user")
	if err != nil {
		return err
	}
	var in struct {
		Name      *string `json:"name"`
		DND       *bool   `json:"dnd"`
		Voicemail *bool   `json:"voicemail"`
		Recording *bool   `json:"recording"`
		ForwardTo *string `json:"forward_to"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE extensions SET name=COALESCE($3,name), dnd=COALESCE($4,dnd), voicemail=COALESCE($5,voicemail),
		recording=COALESCE($6,recording), forward_to=CASE WHEN $7::text IS NULL THEN forward_to ELSE NULLIF($7,'') END
		WHERE id=$1 AND tenant_id=$2 AND status='active'`, r.PathValue("id"), t, in.Name, in.DND, in.Voicemail, in.Recording, in.ForwardTo)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) deleteExtension(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	if err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error { return DeleteExtension(r.Context(), tx, t, r.PathValue("id")) }); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

type sipCreds struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Domain   string `json:"domain"`
	WSS      string `json:"wss_url"`
	Realm    string `json:"realm"`
	Number   string `json:"extension"`
	Name     string `json:"display_name"`
}

func (h *Handler) creds(r *http.Request, tenantID, extID string) (*sipCreds, error) {
	var enc []byte
	c := &sipCreds{Domain: h.D.Cfg.SIPDomain, WSS: h.D.Cfg.WSSURL, Realm: Realm}
	if err := h.D.DB.QueryRow(r.Context(), `SELECT sip_username, secret_enc, number, name FROM extensions WHERE id=$1 AND tenant_id=$2 AND status='active'`,
		extID, tenantID).Scan(&c.Username, &enc, &c.Number, &c.Name); err != nil {
		return nil, httpx.ErrNotFound
	}
	pw, err := h.D.Sealer.Open(enc)
	if err != nil {
		return nil, err
	}
	c.Password = pw
	return c, nil
}

// revealCredentials shows SIP credentials in the portal only (never by SMS/email). Audited.
func (h *Handler) revealCredentials(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	c, err := h.creds(r, t, r.PathValue("id"))
	if err != nil {
		return err
	}
	p := httpx.PrincipalFrom(r.Context())
	h.D.DB.Exec(r.Context(), `INSERT INTO audit_log(tenant_id,actor_id,action,target,ip) VALUES ($1,$2,'extension.credentials.reveal',$3,$4)`,
		t, p.UserID, r.PathValue("id"), httpx.ClientIP(r))
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, 200, c)
	return nil
}

func (h *Handler) rotate(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		_, err := RotateSecret(r.Context(), tx, h.D.Sealer, t, r.PathValue("id"))
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// qrToken issues a 10-minute one-time token shown as a QR code; the mobile app redeems it for credentials.
func (h *Handler) qrToken(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin", "agent", "pbx_user", "supervisor")
	if err != nil {
		return err
	}
	var ok bool
	h.D.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM extensions WHERE id=$1 AND tenant_id=$2 AND status='active')`, r.PathValue("id"), t).Scan(&ok)
	if !ok {
		return httpx.ErrNotFound
	}
	tok := security.RandomToken(24)
	exp := time.Now().Add(10 * time.Minute)
	if _, err := h.D.DB.Exec(r.Context(), `INSERT INTO provisioning_qr_tokens(token_hash,extension_id,expires_at) VALUES ($1,$2,$3)`,
		security.SHA256Hex(tok), r.PathValue("id"), exp); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"token": tok, "expires_at": exp,
		"qr_payload": "racetalk://provision?api=" + h.D.Cfg.APIBaseURL + "&token=" + tok})
	return nil
}

func (h *Handler) redeemQR(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var extID, tenantID string
	err := h.D.DB.QueryRow(r.Context(), `UPDATE provisioning_qr_tokens q SET used_at=now() FROM extensions e
		WHERE q.token_hash=$1 AND q.used_at IS NULL AND q.expires_at > now() AND e.id=q.extension_id
		RETURNING e.id, e.tenant_id`, security.SHA256Hex(in.Token)).Scan(&extID, &tenantID)
	if err != nil {
		return httpx.Err(410, "token_invalid", "QR code expired or already used")
	}
	c, err := h.creds(r, tenantID, extID)
	if err != nil {
		return err
	}
	// a per-install key lets the app register its push token later (POST /public/v1/devices/push)
	key := security.RandomToken(24)
	if _, err := h.D.DB.Exec(r.Context(), `INSERT INTO extension_devices(extension_id,tenant_id,device_key_hash) VALUES ($1,$2,$3)`,
		extID, tenantID, security.SHA256Hex(key)); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, 200, map[string]any{"sip": c, "device_key": key})
	return nil
}

// registerPush stores the app's push token (FCM on Android, PushKit VoIP on iOS) for its extension.
func (h *Handler) registerPush(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Platform   string `json:"platform"`
		Kind       string `json:"push_kind"`
		Token      string `json:"push_token"`
		AppVersion string `json:"app_version"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if (in.Platform != "android" && in.Platform != "ios") || (in.Kind != "fcm" && in.Kind != "apns_voip") || len(in.Token) < 20 || len(in.Token) > 4096 {
		return httpx.BadRequest("platform, push_kind and push_token are required")
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE extension_devices SET platform=$2, push_kind=$3, push_token=$4, app_version=$5, last_seen_at=now()
		WHERE device_key_hash=$1`, security.SHA256Hex(r.Header.Get("X-Device-Key")), in.Platform, in.Kind, in.Token, in.AppVersion)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrUnauthorized
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------- agents & queues

type Agent struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Extension *string `json:"extension"`
	State     string  `json:"state"`
	UserID    *string `json:"user_id"`
	Email     *string `json:"email"`
}

func (h *Handler) listAgents(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT a.id,a.name,e.number,a.state,a.user_id,u.email FROM agents a
		LEFT JOIN extensions e ON e.id=a.extension_id LEFT JOIN users u ON u.id=a.user_id
		WHERE a.tenant_id=$1 ORDER BY a.name`, []any{t}, func(row pgx.CollectableRow) (Agent, error) {
		var a Agent
		err := row.Scan(&a.ID, &a.Name, &a.Extension, &a.State, &a.UserID, &a.Email)
		return a, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"agents": out})
	return nil
}

func (h *Handler) createAgent(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin", "supervisor")
	if err != nil {
		return err
	}
	var in struct {
		Name        string  `json:"name"`
		ExtensionID *string `json:"extension_id"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var id string
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		if in.ExtensionID != nil {
			var ok bool
			tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM extensions WHERE id=$1 AND tenant_id=$2)`, *in.ExtensionID, t).Scan(&ok)
			if !ok {
				return httpx.BadRequest("unknown extension")
			}
		}
		var err error
		id, err = CreateAgent(r.Context(), tx, t, in.Name, in.ExtensionID, nil)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) agentState(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "agent", "supervisor", "tenant_admin")
	if err != nil {
		return err
	}
	var in struct {
		State string `json:"state"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE agents SET state=$3 WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t, in.State)
	if err != nil {
		return httpx.BadRequest("invalid state")
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

type Queue struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Strategy string   `json:"strategy"`
	Members  []string `json:"members"`
}

func (h *Handler) listQueues(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT q.id,q.name,q.strategy, COALESCE(array_agg(a.name ORDER BY m.penalty) FILTER (WHERE a.id IS NOT NULL), '{}')
		FROM queues q LEFT JOIN queue_members m ON m.queue_id=q.id LEFT JOIN agents a ON a.id=m.agent_id
		WHERE q.tenant_id=$1 GROUP BY q.id ORDER BY q.name`, []any{t}, func(row pgx.CollectableRow) (Queue, error) {
		var q Queue
		err := row.Scan(&q.ID, &q.Name, &q.Strategy, &q.Members)
		return q, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"queues": out})
	return nil
}

func (h *Handler) createQueue(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin", "supervisor")
	if err != nil {
		return err
	}
	var in struct {
		Name     string   `json:"name"`
		Strategy string   `json:"strategy"`
		AgentIDs []string `json:"agent_ids"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var id string
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var err error
		id, err = CreateQueue(r.Context(), tx, t, in.Name, in.Strategy, in.AgentIDs)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) queueMembers(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin", "supervisor")
	if err != nil {
		return err
	}
	var in struct {
		AgentIDs []string `json:"agent_ids"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var ok bool
		tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM queues WHERE id=$1 AND tenant_id=$2)`, r.PathValue("id"), t).Scan(&ok)
		if !ok {
			return httpx.ErrNotFound
		}
		return SetQueueMembers(r.Context(), tx, t, r.PathValue("id"), in.AgentIDs)
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------- flows

type Flow struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Definition json.RawMessage `json:"definition"`
	Version    int             `json:"version"`
	Published  bool            `json:"published"`
}

func (h *Handler) listFlows(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT id,kind,name,definition,version,published FROM flows WHERE tenant_id=$1 ORDER BY kind,name`, []any{t},
		func(row pgx.CollectableRow) (Flow, error) {
			var f Flow
			err := row.Scan(&f.ID, &f.Kind, &f.Name, &f.Definition, &f.Version, &f.Published)
			return f, err
		})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"flows": out})
	return nil
}

func (h *Handler) createFlow(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	var in struct {
		Kind       string          `json:"kind"`
		Name       string          `json:"name"`
		Definition json.RawMessage `json:"definition"`
		Published  bool            `json:"published"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	def, err := flow.Parse(in.Definition)
	if err != nil {
		return httpx.Unprocessable("invalid_flow", err.Error())
	}
	var id string
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var err error
		id, err = CreateFlow(r.Context(), tx, t, in.Kind, in.Name, def, in.Published, nil)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) updateFlow(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	var in struct {
		Definition json.RawMessage `json:"definition"`
		Published  bool            `json:"published"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if _, err := flow.Parse(in.Definition); err != nil {
		return httpx.Unprocessable("invalid_flow", err.Error())
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE flows SET definition=$3, published=$4, version=version+1, updated_at=now() WHERE id=$1 AND tenant_id=$2`,
		r.PathValue("id"), t, []byte(in.Definition), in.Published)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------- numbers, routes, CDRs

type TenantNumber struct {
	ID         string  `json:"id"`
	Number     string  `json:"number"`
	Kind       string  `json:"kind"`
	Status     string  `json:"status"`
	TargetType *string `json:"target_type"`
	TargetID   *string `json:"target_id"`
}

func (h *Handler) listNumbers(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT d.id,d.number,d.kind,d.status,ir.target_type,ir.target_id::text FROM dids d
		LEFT JOIN inbound_routes ir ON ir.did_id=d.id WHERE d.tenant_id=$1 ORDER BY d.number`, []any{t},
		func(row pgx.CollectableRow) (TenantNumber, error) {
			var n TenantNumber
			err := row.Scan(&n.ID, &n.Number, &n.Kind, &n.Status, &n.TargetType, &n.TargetID)
			return n, err
		})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"numbers": out})
	return nil
}

func (h *Handler) setRoute(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r, "tenant_admin")
	if err != nil {
		return err
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		return SetInboundRoute(r.Context(), tx, t, r.PathValue("id"), in.TargetType, in.TargetID)
	}); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

type CDRRow struct {
	CallID      string    `json:"call_id"`
	Module      string    `json:"module"`
	Direction   string    `json:"direction"`
	Src         string    `json:"src"`
	Dst         string    `json:"dst"`
	StartedAt   time.Time `json:"started_at"`
	Billsec     int       `json:"billsec"`
	Disposition string    `json:"disposition"`
	CostMinor   int64     `json:"cost_minor"`
	BundleSecs  int       `json:"bundle_seconds"`
}

func (h *Handler) listCDRs(w http.ResponseWriter, r *http.Request) error {
	t, _, err := h.tenant(r)
	if err != nil {
		return err
	}
	out, err := list(r, h.D.DB, `SELECT call_id,module,direction,src,dst,started_at,billsec,disposition,cost_minor,bundle_seconds
		FROM cdrs WHERE tenant_id=$1 ORDER BY started_at DESC LIMIT 200`, []any{t}, func(row pgx.CollectableRow) (CDRRow, error) {
		var c CDRRow
		err := row.Scan(&c.CallID, &c.Module, &c.Direction, &c.Src, &c.Dst, &c.StartedAt, &c.Billsec, &c.Disposition, &c.CostMinor, &c.BundleSecs)
		return c, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"cdrs": out})
	return nil
}
