// Package connect is the integration surface: outbound webhooks (HMAC-signed, retried), CRM connections,
// click-to-call, screen-pop lookup and the Voice OTP API.
package connect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/security"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

// ClickDialer places click-to-call calls (ARI in production, log in dev).
type ClickDialer interface {
	ClickToCall(ctx context.Context, tenantID, extUser, to, callerID string, maxSeconds int64) (string, error)
}

type LogClickDialer struct{}

func (LogClickDialer) ClickToCall(_ context.Context, _, ext, _, _ string, _ int64) (string, error) {
	slog.Info("click-to-call (log driver, no real call)", "extension", ext)
	return "dev-c2c-" + security.RandomToken(6), nil
}

type Handler struct {
	D     *app.Deps
	Click ClickDialer
	Orig  voiceblast.Originator
	HTTP  *http.Client
}

var Vendors = []map[string]string{
	{"code": "zoho", "name": "Zoho CRM", "auth": "oauth"},
	{"code": "hubspot", "name": "HubSpot", "auth": "oauth"},
	{"code": "salesforce", "name": "Salesforce", "auth": "oauth"},
	{"code": "odoo", "name": "Odoo", "auth": "api_key"},
	{"code": "erpnext", "name": "ERPNext", "auth": "api_key"},
	{"code": "bitrix24", "name": "Bitrix24", "auth": "webhook"},
	{"code": "freshsales", "name": "Freshsales", "auth": "api_key"},
	{"code": "webhook", "name": "Generic webhook", "auth": "webhook"},
}

var WebhookEvents = []string{"call.ended", "tenant.provisioned", "campaign.completed", "campaign.running", "campaign.paused",
	"wallet.topped_up", "subscription.renewed", "subscription.past_due", "voicemail.new", "ai.handoff"}

func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/webhooks", wrap(httpx.H(h.listHooks)))
	mux.Handle("POST /api/v1/webhooks", wrap(httpx.H(h.createHook)))
	mux.Handle("DELETE /api/v1/webhooks/{id}", wrap(httpx.H(h.deleteHook)))
	mux.Handle("GET /api/v1/integrations", wrap(httpx.H(h.listCRM)))
	mux.Handle("POST /api/v1/integrations/{vendor}", wrap(httpx.H(h.connectCRM)))
	mux.Handle("DELETE /api/v1/integrations/{vendor}", wrap(httpx.H(h.disconnectCRM)))
	mux.Handle("GET /api/v1/crm/lookup", wrap(httpx.H(h.lookup)))
	mux.Handle("POST /api/v1/calls/click-to-call", wrap(httpx.H(h.clickToCall)))
	mux.Handle("POST /api/v1/otp/voice", wrap(httpx.H(h.sendOTP)))
	mux.Handle("POST /api/v1/otp/voice/{id}/verify", wrap(httpx.H(h.verifyOTP)))
}

// ---------------------------------------------------------------- webhooks

func (h *Handler) listHooks(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id,url,events,active FROM webhooks WHERE tenant_id=$1 ORDER BY created_at`, t)
	if err != nil {
		return err
	}
	type W struct {
		ID     string   `json:"id"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
		Active bool     `json:"active"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (W, error) {
		var x W
		err := r.Scan(&x.ID, &x.URL, &x.Events, &x.Active)
		return x, err
	})
	if out == nil {
		out = []W{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"webhooks": out, "events": WebhookEvents})
	return nil
}

func (h *Handler) createHook(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin", "developer"); err != nil {
		return err
	}
	var in struct {
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return httpx.BadRequest("webhook URL must be https")
	}
	if isPrivateHost(u.Hostname()) {
		return httpx.BadRequest("webhook URL must be a public host")
	}
	if len(in.Events) == 0 {
		in.Events = []string{"call.ended"}
	}
	secret := "whsec_" + security.RandomToken(24)
	var id string
	if err := h.D.DB.QueryRow(r.Context(), `INSERT INTO webhooks(tenant_id,url,secret_enc,events) VALUES ($1,$2,$3,$4) RETURNING id`,
		t, in.URL, h.D.Sealer.Seal(secret), in.Events).Scan(&id); err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id, "secret": secret, "note": "shown once; verify X-RaceTalk-Signature with it"})
	return nil
}

func isPrivateHost(host string) bool {
	h := strings.ToLower(host)
	return h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		strings.HasPrefix(h, "10.") || strings.HasPrefix(h, "192.168.") || strings.HasPrefix(h, "127.") || strings.HasPrefix(h, "169.254.") ||
		(strings.HasPrefix(h, "172.") && func() bool {
			p := strings.Split(h, ".")
			if len(p) < 2 {
				return false
			}
			n, _ := strconv.Atoi(p[1])
			return n >= 16 && n <= 31
		}())
}

func (h *Handler) deleteHook(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `DELETE FROM webhooks WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t)
	w.WriteHeader(204)
	return nil
}

// Sign returns the X-RaceTalk-Signature header value: t=<unix>,v1=<hex hmac-sha256 of "<t>.<body>">.
func Sign(secret string, ts int64, body []byte) string {
	return fmt.Sprintf("t=%d,v1=%s", ts, security.HMACSHA256Hex([]byte(secret), append([]byte(strconv.FormatInt(ts, 10)+"."), body...)))
}

// Subscriber delivers outbox events to tenant webhooks. Failed deliveries are retried by RetryDeliveries.
func (h *Handler) Subscriber(ctx context.Context, e events.Event) error {
	if e.TenantID == nil {
		return nil
	}
	rows, err := h.D.DB.Query(ctx, `SELECT id FROM webhooks WHERE tenant_id=$1 AND active AND $2 = ANY(events)`, *e.TenantID, e.Type)
	if err != nil {
		return err
	}
	ids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		h.D.DB.Exec(ctx, `INSERT INTO webhook_deliveries(webhook_id,event_id,next_try_at) VALUES ($1,$2,now()) ON CONFLICT DO NOTHING`, id, e.EventID)
	}
	return nil
}

// RetryDeliveries sends due deliveries with exponential backoff (max 8 attempts).
func (h *Handler) RetryDeliveries(ctx context.Context) error {
	rows, err := h.D.DB.Query(ctx, `SELECT d.id, w.url, w.secret_enc, o.event_id, o.type, o.payload, o.created_at, d.attempts
		FROM webhook_deliveries d JOIN webhooks w ON w.id=d.webhook_id JOIN outbox_events o ON o.event_id=d.event_id
		WHERE d.next_try_at <= now() AND (d.status IS NULL OR d.status >= 300) AND d.attempts < 8 ORDER BY d.id LIMIT 50`)
	if err != nil {
		return err
	}
	type job struct {
		id                 int64
		url, eid, typ      string
		sec, payload       []byte
		at                 time.Time
		attempts           int
	}
	var jobs []job
	for rows.Next() {
		var j job
		rows.Scan(&j.id, &j.url, &j.sec, &j.eid, &j.typ, &j.payload, &j.at, &j.attempts)
		jobs = append(jobs, j)
	}
	rows.Close()
	cl := h.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	for _, j := range jobs {
		secret, err := h.D.Sealer.Open(j.sec)
		if err != nil {
			continue
		}
		body, _ := json.Marshal(map[string]any{"id": j.eid, "type": j.typ, "created_at": j.at, "data": json.RawMessage(j.payload)})
		ts := time.Now().Unix()
		req, _ := http.NewRequestWithContext(ctx, "POST", j.url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-RaceTalk-Event", j.typ)
		req.Header.Set("X-RaceTalk-Signature", Sign(secret, ts, body))
		status, errText := 0, ""
		res, err := cl.Do(req)
		if err != nil {
			errText = err.Error()
		} else {
			status = res.StatusCode
			res.Body.Close()
		}
		backoff := time.Duration(1<<min(j.attempts, 10)) * 30 * time.Second
		h.D.DB.Exec(ctx, `UPDATE webhook_deliveries SET status=$2, attempts=attempts+1, last_error=NULLIF($3,''), next_try_at=now()+$4::interval WHERE id=$1`,
			j.id, status, errText, fmt.Sprintf("%d seconds", int(backoff.Seconds())))
	}
	return nil
}

// ---------------------------------------------------------------- CRM

func (h *Handler) listCRM(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT vendor,status FROM crm_connections WHERE tenant_id=$1`, t)
	if err != nil {
		return err
	}
	status := map[string]string{}
	for rows.Next() {
		var v, s string
		rows.Scan(&v, &s)
		status[v] = s
	}
	rows.Close()
	var out []map[string]string
	for _, v := range Vendors {
		m := map[string]string{"code": v["code"], "name": v["name"], "auth": v["auth"], "status": "not_connected"}
		if s, ok := status[v["code"]]; ok {
			m["status"] = s
		}
		out = append(out, m)
	}
	httpx.JSON(w, 200, map[string]any{"integrations": out})
	return nil
}

// connectCRM stores API-key / webhook style credentials (encrypted). OAuth vendors redirect through
// /integrations/<vendor>/callback once the owner registers the OAuth app (deploy guide §9).
func (h *Handler) connectCRM(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	vendor := r.PathValue("vendor")
	var auth string
	for _, v := range Vendors {
		if v["code"] == vendor {
			auth = v["auth"]
		}
	}
	if auth == "" {
		return httpx.ErrNotFound
	}
	var in struct {
		BaseURL string `json:"base_url"`
		Token   string `json:"token"`
		Options map[string]any `json:"options"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if auth == "oauth" && in.Token == "" {
		httpx.JSON(w, 200, map[string]any{"status": "pending", "authorize_url": h.D.Cfg.PublicBaseURL + "/integrations/" + vendor + "/start"})
		return nil
	}
	cfg, _ := json.Marshal(map[string]any{"base_url": in.BaseURL, "options": in.Options})
	if _, err := h.D.DB.Exec(r.Context(), `INSERT INTO crm_connections(tenant_id,vendor,status,config,token_enc) VALUES ($1,$2,'connected',$3,$4)
		ON CONFLICT (tenant_id,vendor) DO UPDATE SET status='connected', config=EXCLUDED.config, token_enc=EXCLUDED.token_enc`,
		t, vendor, cfg, h.D.Sealer.Seal(in.Token)); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"status": "connected"})
	return nil
}

func (h *Handler) disconnectCRM(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `UPDATE crm_connections SET status='disabled', token_enc=NULL WHERE tenant_id=$1 AND vendor=$2`, t, r.PathValue("vendor"))
	w.WriteHeader(204)
	return nil
}

// lookup powers screen pop: local contacts + call history (CRM connectors add vendor records).
func (h *Handler) lookup(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	phone := billing.NormalizeBD(r.URL.Query().Get("phone"))
	var name *string
	var vars []byte
	h.D.DB.QueryRow(r.Context(), `SELECT name, vars FROM contacts WHERE tenant_id=$1 AND phone=$2 ORDER BY name NULLS LAST LIMIT 1`, t, phone).Scan(&name, &vars)
	var calls int
	var last *time.Time
	h.D.DB.QueryRow(r.Context(), `SELECT count(*), max(started_at) FROM cdrs WHERE tenant_id=$1 AND (src=$2 OR dst=$2)`, t, phone).Scan(&calls, &last)
	httpx.JSON(w, 200, map[string]any{"phone": phone, "name": name, "fields": json.RawMessage(orEmpty(vars)), "previous_calls": calls, "last_call_at": last})
	return nil
}

func orEmpty(b []byte) []byte {
	if len(b) == 0 {
		return []byte("{}")
	}
	return b
}

func (h *Handler) clickToCall(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireScope(r, "calls:write"); err != nil {
		return err
	}
	var in struct {
		Extension string `json:"extension"`
		To        string `json:"to"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var user, cid string
	if h.D.DB.QueryRow(r.Context(), `SELECT sip_username, COALESCE((SELECT number FROM caller_ids WHERE tenant_id=$1 AND is_default LIMIT 1),'')
		FROM extensions WHERE tenant_id=$1 AND number=$2 AND status='active'`, t, in.Extension).Scan(&user, &cid) != nil {
		return httpx.BadRequest("unknown extension")
	}
	auth, err := billing.Authorize(r.Context(), h.D.DB, t, in.To)
	if err != nil {
		return err
	}
	if !auth.Allowed {
		return httpx.PaymentRequired(auth.Reason, "call not allowed: "+auth.Reason)
	}
	id, err := h.Click.ClickToCall(r.Context(), t, user, in.To, cid, auth.MaxSeconds)
	if err != nil {
		return err
	}
	httpx.JSON(w, 202, map[string]any{"call_id": id})
	return nil
}

// ---------------------------------------------------------------- voice OTP

func spaced(code string) string { return strings.Join(strings.Split(code, ""), " ") }

func (h *Handler) sendOTP(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireScope(r, "otp:send"); err != nil {
		return err
	}
	var in struct {
		To       string `json:"to"`
		Length   int    `json:"length"`
		Language string `json:"language"`
		Brand    string `json:"brand"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	phone := billing.NormalizeBD(in.To)
	if len(phone) < 11 {
		return httpx.BadRequest("invalid phone")
	}
	var recent int
	h.D.DB.QueryRow(r.Context(), `SELECT count(*) FROM voice_otps WHERE tenant_id=$1 AND phone=$2 AND created_at > now()-interval '10 minutes'`, t, phone).Scan(&recent)
	if recent >= 3 {
		return httpx.Err(429, "otp_rate_limited", "too many codes to this number; try later")
	}
	n := min(max(in.Length, 4), 8)
	code := security.RandomDigits(n)
	brand := in.Brand
	if brand == "" {
		brand = "your service"
	}
	text := fmt.Sprintf("Your %s verification code is %s. I repeat, %s.", brand, spaced(code), spaced(code))
	if in.Language == "bn" {
		text = fmt.Sprintf("আপনার %s ভেরিফিকেশন কোড %s। আবার বলছি, %s।", brand, spaced(code), spaced(code))
	}
	var id string
	if err := h.D.DB.QueryRow(r.Context(), `INSERT INTO voice_otps(tenant_id,phone,code_hash,expires_at) VALUES ($1,$2,$3,now()+interval '5 minutes') RETURNING id`,
		t, phone, security.SHA256Hex(t+phone+code)).Scan(&id); err != nil {
		return err
	}
	auth, err := billing.Authorize(r.Context(), h.D.DB, t, phone)
	if err != nil {
		return err
	}
	if !auth.Allowed {
		return httpx.PaymentRequired(auth.Reason, "OTP call not allowed: "+auth.Reason)
	}
	msg, _ := json.Marshal(map[string]any{"tts": map[string]string{"bn": text, "en": text}})
	callID, err := h.Orig.Originate(r.Context(), voiceblast.CallRequest{TenantID: t, ContactID: id, To: phone, Message: msg, MaxSeconds: 60})
	if err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `UPDATE voice_otps SET call_id=$2 WHERE id=$1`, id, callID)
	httpx.JSON(w, 202, map[string]any{"id": id, "call_id": callID, "expires_in": 300})
	return nil
}

func (h *Handler) verifyOTP(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Code string `json:"code"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var phone, hash string
	var attempts int
	var exp time.Time
	var verified *time.Time
	if h.D.DB.QueryRow(r.Context(), `SELECT phone, code_hash, attempts, expires_at, verified_at FROM voice_otps WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t).
		Scan(&phone, &hash, &attempts, &exp, &verified) != nil {
		return httpx.ErrNotFound
	}
	if verified != nil || attempts >= 5 || time.Now().After(exp) {
		httpx.JSON(w, 200, map[string]any{"valid": false, "reason": "expired_or_used"})
		return nil
	}
	ok := security.ConstantTimeEqual(hash, security.SHA256Hex(t+phone+strings.TrimSpace(in.Code)))
	if ok {
		h.D.DB.Exec(r.Context(), `UPDATE voice_otps SET verified_at=now() WHERE id=$1`, r.PathValue("id"))
	} else {
		h.D.DB.Exec(r.Context(), `UPDATE voice_otps SET attempts=attempts+1 WHERE id=$1`, r.PathValue("id"))
	}
	httpx.JSON(w, 200, map[string]any{"valid": ok})
	return nil
}
