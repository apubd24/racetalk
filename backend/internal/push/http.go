package push

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Handler struct {
	S     *Service
	Token string // X-Internal-Token shared with Asterisk
}

func (h *Handler) Routes(mux *http.ServeMux, admin func(http.HandlerFunc) http.Handler) {
	// Asterisk (rt-wake in the dialplan)
	mux.HandleFunc("GET /internal/v1/push/wake", h.guard(h.wake))
	mux.HandleFunc("GET /internal/v1/push/ready", h.guard(h.ready))
	// the app, after the user taps Decline / Answer on the call screen
	mux.HandleFunc("POST /public/v1/devices/call-event", httpx.H(h.callEvent))
	// Global Admin > Mobile push
	mux.Handle("GET /admin/v1/push/config", admin(httpx.H(h.getConfig)))
	mux.Handle("PUT /admin/v1/push/config", admin(httpx.H(h.putConfig)))
	mux.Handle("POST /admin/v1/push/test", admin(httpx.H(h.test)))
	mux.Handle("GET /admin/v1/push/log", admin(httpx.H(h.log)))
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
		w.Header().Set("Content-Type", "text/plain")
		return fn(w, r)
	})
}

// wake answers the number of seconds to wait ("0" = none sent).
func (h *Handler) wake(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	n, err := h.S.Wake(r.Context(), q.Get("tenant"), splitUsers(q.Get("users")), q.Get("call"), q.Get("caller"), q.Get("name"))
	if err != nil {
		n = 0
	}
	_, err = w.Write([]byte(strconv.Itoa(n)))
	return err
}

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) error {
	v := "0"
	if h.S.Ready(r.Context(), r.URL.Query().Get("call")) {
		v = "1"
	}
	_, err := w.Write([]byte(v))
	return err
}

func (h *Handler) callEvent(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CallID string `json:"call_id"`
		Event  string `json:"event"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	key := r.Header.Get("X-Device-Key")
	if key == "" {
		return httpx.ErrUnauthorized
	}
	if err := h.S.DeviceEvent(r.Context(), key, in.CallID, in.Event); err != nil {
		return httpx.Err(404, "not_found", err.Error())
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) getConfig(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, fcm, apns, errs := h.S.load(ctx)
	var devices struct{ Android, IOS, NoToken int }
	h.S.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE push_kind='fcm' AND push_token IS NOT NULL),
		count(*) FILTER (WHERE push_kind='apns_voip' AND push_token IS NOT NULL), count(*) FILTER (WHERE push_token IS NULL)
		FROM extension_devices`).Scan(&devices.Android, &devices.IOS, &devices.NoToken)
	var sent, failed int
	h.S.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status<>'failed'), count(*) FILTER (WHERE status='failed')
		FROM push_wakes WHERE created_at > now() - interval '24 hours'`).Scan(&sent, &failed)
	httpx.JSON(w, 200, map[string]any{"config": c, "fcm_ready": fcm != nil, "apns_ready": apns != nil, "errors": errs,
		"devices":  map[string]int{"android": devices.Android, "ios": devices.IOS, "no_token": devices.NoToken},
		"last_24h": map[string]int{"sent": sent, "failed": failed}})
	return nil
}

func (h *Handler) putConfig(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Config Config            `json:"config"`
		Keys   map[string]string `json:"keys"` // only keys being changed; "" clears
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	c := in.Config
	if c.WaitSeconds == 0 {
		c.WaitSeconds = 8
	}
	if c.WaitSeconds < 3 || c.WaitSeconds > 20 {
		return httpx.BadRequest("wait must be 3 to 20 seconds")
	}
	if v := in.Keys["push.fcm"]; v != "" {
		if _, err := NewFCM(v, c.FCMProjectID); err != nil {
			return httpx.BadRequest("Firebase: " + err.Error())
		}
	}
	if v := in.Keys["push.apns"]; v != "" {
		if _, err := NewAPNs(v, c.APNsTeamID, c.APNsKeyID, c.APNsBundleID, c.APNsProduction); err != nil {
			return httpx.BadRequest("Apple: " + err.Error())
		}
	}
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	ctx := r.Context()
	b, _ := json.Marshal(c)
	if _, err := h.S.DB.Exec(ctx, `INSERT INTO platform_settings(key,value,updated_by) VALUES ('push.config',$1,$2)
		ON CONFLICT (key) DO UPDATE SET value=$1, updated_at=now(), updated_by=$2`, b, actor); err != nil {
		return err
	}
	for k, v := range in.Keys {
		if k != "push.fcm" && k != "push.apns" {
			return httpx.BadRequest("unknown key " + k)
		}
		var sealed []byte
		if v != "" {
			sealed = h.S.Sealer.Seal(v)
		}
		if _, err := h.S.DB.Exec(ctx, `INSERT INTO platform_settings(key,secret,updated_by) VALUES ($1,$2,$3)
			ON CONFLICT (key) DO UPDATE SET secret=$2, updated_at=now(), updated_by=$3`, k, sealed, actor); err != nil {
			return err
		}
	}
	h.S.DB.Exec(ctx, `INSERT INTO audit_log(actor_id,action,ip) VALUES ($1,'push.config.update',$2)`, actor, httpx.ClientIP(r))
	h.S.Forget()
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// test sends a test wake to every app device of one extension (by tenant slug + number).
func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Tenant    string `json:"tenant"`
		Extension string `json:"extension"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	var tenantID, user string
	if err := h.S.DB.QueryRow(ctx, `SELECT e.tenant_id::text, e.sip_username FROM extensions e JOIN tenants t ON t.id=e.tenant_id
		WHERE t.slug=$1 AND e.number=$2`, in.Tenant, in.Extension).Scan(&tenantID, &user); err != nil {
		return httpx.Err(404, "not_found", "no such extension")
	}
	b := make([]byte, 6)
	rand.Read(b)
	callID := "test-" + hex.EncodeToString(b)
	n, err := h.S.Wake(ctx, tenantID, []string{user}, callID, "raceTalk", "Push test")
	if err != nil {
		return err
	}
	rows, _ := h.S.DB.Query(ctx, `SELECT kind, status, coalesce(error,'') FROM push_wakes WHERE call_id=$1`, callID)
	res := []map[string]string{}
	for rows != nil && rows.Next() {
		var k, s, e string
		rows.Scan(&k, &s, &e)
		res = append(res, map[string]string{"kind": k, "status": s, "error": e})
	}
	if rows != nil {
		rows.Close()
	}
	httpx.JSON(w, 200, map[string]any{"sent": n > 0, "results": res, "note": "devices whose app is open and registered are skipped"})
	return nil
}

func (h *Handler) log(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.S.DB.Query(r.Context(), `SELECT w.created_at, t.slug, w.sip_username, w.kind, w.status, coalesce(w.error,''), w.call_id
		FROM push_wakes w JOIN tenants t ON t.id=w.tenant_id ORDER BY w.created_at DESC LIMIT 100`)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var at any
		var slug, user, kind, status, e, call string
		if rows.Scan(&at, &slug, &user, &kind, &status, &e, &call) == nil {
			out = append(out, map[string]any{"at": at, "tenant": slug, "user": user, "kind": kind, "status": status, "error": e, "call_id": call})
		}
	}
	httpx.JSON(w, 200, map[string]any{"items": out})
	return nil
}
