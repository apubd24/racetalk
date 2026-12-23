// Package callcontrol is the boundary with Asterisk. "Go decides, Asterisk executes":
//   - the dialplan (deploy/asterisk/extensions.conf) asks /internal/v1/dialplan/* what to do next and
//     gets one pipe-separated instruction back (play, prompt, dial, voicemail, ai, hangup);
//   - outbound calls (campaigns, click-to-call, voice OTP) are originated through ARI;
//   - every finished call posts its CDR to /internal/v1/cdrs for rating.
package callcontrol

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/flow"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/push"
	"github.com/apubd24/racetalk/backend/internal/security"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

// ---------------------------------------------------------------- TTS keys

// TTSKey names the sound file Asterisk plays for a TTS text: sounds/rt/tts/<key>.
// The TTS renderer worker fills tts_cache entries with status=pending.
func TTSKey(ctx context.Context, q db.Querier, lang, text string) string {
	if text == "" {
		return ""
	}
	h := sha1.Sum([]byte(lang + "|default|" + text))
	key := hex.EncodeToString(h[:])
	q.Exec(ctx, `INSERT INTO tts_cache(key,lang,text) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, key, lang, text)
	return "rt/tts/" + key
}

// ---------------------------------------------------------------- ARI originate

type ARI struct {
	BaseURL, User, Pass string
	Trunk               string // PJSIP endpoint of the carrier pair, e.g. "carrier"
	HTTP                *http.Client
	DB                  db.Querier // for TTS keys of one-off calls (voice OTP)
}

// Originate places a call into dialplan context rt-campaign. It implements voiceblast.Originator.
func (a *ARI) Originate(ctx context.Context, r voiceblast.CallRequest) (string, error) {
	callID := fmt.Sprintf("rt-%s", security.RandomToken(12))
	var msg struct {
		TTS   map[string]string `json:"tts"`
		Audio string            `json:"audio_key"`
	}
	json.Unmarshal(r.Message, &msg)
	vars := map[string]string{
		"RT_CALL_ID": callID, "RT_TENANT": r.TenantID, "RT_CAMPAIGN": r.CampaignID, "RT_CONTACT": r.ContactID,
		"RT_MAX_MS": strconv.FormatInt(r.MaxSeconds*1000, 10), "RT_DST": r.To,
		// runs even when the callee never answers, so every attempt gets a result + CDR
		"CHANNEL(hangup_handler_push)": "rt-hangup,s,1(outbound,voiceblast)",
	}
	if r.CampaignID == "" {
		// one-off announcement (voice OTP): the dialplan plays RT_SOUND instead of asking for a campaign
		vars["CHANNEL(hangup_handler_push)"] = "rt-hangup,s,1(outbound,pbx)"
		text := msg.TTS["bn"]
		if text == "" {
			text = msg.TTS["en"]
		}
		if a.DB != nil {
			vars["RT_SOUND"] = TTSKey(ctx, a.DB, "bn", text)
		}
	}
	body, _ := json.Marshal(map[string]any{"variables": vars})
	q := url.Values{
		"endpoint": {"PJSIP/" + r.To + "@" + a.Trunk}, "context": {"rt-campaign"}, "extension": {"s"}, "priority": {"1"},
		"callerId": {r.CallerID}, "timeout": {"35"}, "channelId": {callID},
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(a.BaseURL, "/")+"/ari/channels?"+q.Encode(), bytes.NewReader(body))
	req.SetBasicAuth(a.User, a.Pass)
	req.Header.Set("Content-Type", "application/json")
	cl := a.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return "", fmt.Errorf("ari originate: http %d", res.StatusCode)
	}
	return callID, nil
}

// ---------------------------------------------------------------- dialplan decision API

type Handler struct {
	D     *app.Deps
	Token string // shared secret with Asterisk / AI gateway (RT_INTERNAL_TOKEN)
	Brain ai.Brain
}

func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/dialplan/inbound", h.guard(h.inbound))
	mux.HandleFunc("GET /internal/v1/dialplan/tenant", h.guard(h.didTenant))
	mux.HandleFunc("GET /internal/v1/dialplan/ivr", h.guard(h.ivr))
	mux.HandleFunc("GET /internal/v1/dialplan/outbound", h.guard(h.outbound))
	mux.HandleFunc("GET /internal/v1/dialplan/campaign", h.guard(h.campaign))
	mux.HandleFunc("POST /internal/v1/cdrs", h.guard(h.cdr))
	mux.HandleFunc("POST /internal/v1/calls/authorize", h.guard(h.authorize))
	mux.HandleFunc("POST /internal/v1/ai/converse", h.guard(h.converse))
	mux.HandleFunc("GET /internal/v1/ai/sessions/{id}", h.guard(h.aiSession))
	mux.HandleFunc("GET /internal/v1/dialplan/ainext", h.guard(h.aiNext))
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

func say(w http.ResponseWriter, parts ...string) error {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err := w.Write([]byte(strings.Join(parts, "|")))
	return err
}

type didInfo struct {
	tenantID, slug, tstatus, targetType, targetID string
}

func (h *Handler) lookupDID(ctx context.Context, did string) (*didInfo, error) {
	n := billing.NormalizeBD(did)
	var d didInfo
	err := h.D.DB.QueryRow(ctx, `SELECT t.id, t.slug, t.status, ir.target_type, ir.target_id::text FROM dids x
		JOIN tenants t ON t.id=x.tenant_id JOIN inbound_routes ir ON ir.did_id=x.id
		WHERE x.status IN ('assigned','reserved') AND (x.number=$1 OR '88'||x.number=$2 OR x.number=$3)`, did, n, strings.TrimPrefix(n, "88")).
		Scan(&d.tenantID, &d.slug, &d.tstatus, &d.targetType, &d.targetID)
	return &d, err
}

// target resolves a route target into one dialplan instruction.
func (h *Handler) target(ctx context.Context, tenantID, slug, kind, ref string, byID bool) []string {
	switch kind {
	case "extension":
		var user string
		col := "number"
		if byID {
			col = "id::text"
		}
		if h.D.DB.QueryRow(ctx, `SELECT sip_username FROM extensions WHERE tenant_id=$1 AND `+col+`=$2 AND status='active' AND NOT dnd`, tenantID, ref).Scan(&user) != nil {
			return []string{"hangup"}
		}
		return h.withWake(ctx, []string{"dial", "PJSIP/" + user, "25", strings.TrimPrefix(user, slug+"_") + "@" + slug}, user)
	case "voicemail":
		return []string{"voicemail", ref + "@" + slug}
	case "queue":
		col := "q.name"
		if byID {
			col = "q.id::text"
		}
		// Ring available agents' endpoints (ring-all here; strategy-aware ACD runs in the call center lane).
		rows, err := h.D.DB.Query(ctx, `SELECT e.sip_username FROM queues q JOIN queue_members m ON m.queue_id=q.id JOIN agents a ON a.id=m.agent_id
			JOIN extensions e ON e.id=a.extension_id WHERE q.tenant_id=$1 AND `+col+`=$2 AND e.status='active' AND a.state<>'break' ORDER BY m.penalty`, tenantID, ref)
		if err != nil {
			return []string{"hangup"}
		}
		users, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		if len(users) == 0 {
			return []string{"hangup"}
		}
		ds := make([]string, len(users))
		for i, u := range users {
			ds[i] = "PJSIP/" + u
		}
		return h.withWake(ctx, []string{"dial", strings.Join(ds, "&"), "30", strings.TrimPrefix(users[0], slug+"_") + "@" + slug}, users...)
	case "ai":
		col := "name"
		if byID {
			col = "id::text"
		}
		var id string
		var enabled bool
		if h.D.DB.QueryRow(ctx, `SELECT id, enabled FROM ai_agents WHERE tenant_id=$1 AND `+col+`=$2`, tenantID, ref).Scan(&id, &enabled) != nil || !enabled {
			return []string{"hangup"}
		}
		var sid string
		if h.D.DB.QueryRow(ctx, `INSERT INTO ai_call_sessions(tenant_id,agent_id) VALUES ($1,$2) RETURNING id`, tenantID, id).Scan(&sid) != nil {
			return []string{"hangup"}
		}
		return []string{"ai", id, sid}
	case "external":
		return []string{"dial", "PJSIP/" + billing.NormalizeBD(ref) + "@carrier", "30", ""}
	}
	return []string{"hangup"}
}

// withWake pads a dial instruction to its 8 fields and adds field 9: the SIP users whose mobile
// app can be woken by a push. The dialplan then calls /internal/v1/push/wake and waits briefly
// for the app to register before it dials (see rt-wake in extensions.conf).
func (h *Handler) withWake(ctx context.Context, parts []string, users ...string) []string {
	wake := push.WakeUsers(ctx, h.D.DB, users)
	if len(wake) == 0 {
		return parts
	}
	for len(parts) < 8 {
		parts = append(parts, "")
	}
	// "~" because a comma would split the dialplan's CURL() arguments
	return append(parts, strings.Join(wake, "~"))
}

// didTenant tells the dialplan which tenant owns a DID ("tenant_id|slug"), so the
// inbound leg's CDR can be posted to the right account. Unknown DIDs return "|".
func (h *Handler) didTenant(w http.ResponseWriter, r *http.Request) error {
	d, err := h.lookupDID(r.Context(), r.URL.Query().Get("did"))
	if err != nil {
		return say(w, "", "")
	}
	return say(w, d.tenantID, d.slug)
}

// inbound: first decision for a call to a DID.
func (h *Handler) inbound(w http.ResponseWriter, r *http.Request) error {
	d, err := h.lookupDID(r.Context(), r.URL.Query().Get("did"))
	if err != nil || d.tstatus == "suspended" || d.tstatus == "archived" {
		return say(w, "hangup")
	}
	switch d.targetType {
	case "flow":
		return h.runFlow(w, r, d.tenantID, d.slug, d.targetID, "", "", 0)
	case "extension", "queue", "ai_agent", "voicemail":
		kind := map[string]string{"ai_agent": "ai"}[d.targetType]
		if kind == "" {
			kind = d.targetType
		}
		if kind == "voicemail" {
			var num string
			h.D.DB.QueryRow(r.Context(), `SELECT number FROM extensions WHERE id=$1`, d.targetID).Scan(&num)
			return say(w, "voicemail", num+"@"+d.slug)
		}
		return say(w, h.target(r.Context(), d.tenantID, d.slug, kind, d.targetID, true)...)
	}
	return say(w, "hangup")
}

// ivr: next step of a flow. Query: tenant, flow, node, tries, input (digits; empty = timeout), lang.
func (h *Handler) ivr(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var slug string
	if h.D.DB.QueryRow(r.Context(), `SELECT slug FROM tenants WHERE id=$1`, q.Get("tenant")).Scan(&slug) != nil {
		return say(w, "hangup")
	}
	// hand-off from an AI agent: "queue:<id>", "extension:<id>", "voicemail:<id>"
	if ho := q.Get("handoff"); ho != "" {
		kind, ref, _ := strings.Cut(ho, ":")
		if kind == "voicemail" {
			var num string
			h.D.DB.QueryRow(r.Context(), `SELECT number FROM extensions WHERE id::text=$1 AND tenant_id=$2`, ref, q.Get("tenant")).Scan(&num)
			return say(w, "voicemail", num+"@"+slug)
		}
		if kind != "queue" && kind != "extension" {
			return say(w, "hangup")
		}
		return say(w, h.target(r.Context(), q.Get("tenant"), slug, kind, ref, true)...)
	}
	tries, _ := strconv.Atoi(q.Get("tries"))
	return h.runFlow(w, r, q.Get("tenant"), slug, q.Get("flow"), q.Get("node"), q.Get("input"), tries)
}

func (h *Handler) runFlow(w http.ResponseWriter, r *http.Request, tenantID, slug, flowID, node, input string, tries int) error {
	var raw []byte
	var lang string
	if h.D.DB.QueryRow(r.Context(), `SELECT f.definition, t.language FROM flows f JOIN tenants t ON t.id=f.tenant_id
		WHERE f.id=$1 AND f.tenant_id=$2 AND f.published`, flowID, tenantID).Scan(&raw, &lang) != nil {
		return say(w, "hangup")
	}
	def, err := flow.Parse(raw)
	if err != nil {
		return say(w, "hangup")
	}
	if l := r.URL.Query().Get("lang"); l != "" {
		lang = l
	}
	var act flow.Action
	if node == "" {
		act, _ = def.Enter(lang, time.Now())
	} else {
		st := flow.State{Node: node, Tries: tries, Lang: lang}
		act = def.Input(&st, input, time.Now())
		tries = st.Tries
	}
	switch act.Kind {
	case "prompt_collect":
		snd := act.Audio
		if snd == "" {
			snd = TTSKey(r.Context(), h.D.DB, lang, act.Prompt)
		}
		if act.Node != node {
			tries = 0
		}
		return say(w, "prompt", snd, flowID, act.Node, strconv.Itoa(act.MaxDigits), strconv.Itoa(act.Timeout), strconv.Itoa(tries))
	case "play":
		snd := act.Audio
		if snd == "" {
			snd = TTSKey(r.Context(), h.D.DB, lang, act.Prompt)
		}
		return say(w, "play", snd, flowID, act.Node)
	case "route":
		if act.Route.Kind == "flow" {
			var id string
			if h.D.DB.QueryRow(r.Context(), `SELECT id FROM flows WHERE tenant_id=$1 AND name=$2 AND published`, tenantID, act.Route.Ref).Scan(&id) == nil {
				return h.runFlow(w, r, tenantID, slug, id, "", "", 0)
			}
			return say(w, "hangup")
		}
		return say(w, h.target(r.Context(), tenantID, slug, act.Route.Kind, act.Route.Ref, false)...)
	}
	return say(w, "hangup")
}

// outbound: an extension dials a number. Query: endpoint (sip username), dst.
func (h *Handler) outbound(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var tenantID, slug, cid string
	if h.D.DB.QueryRow(r.Context(), `SELECT e.tenant_id, t.slug, COALESCE((SELECT number FROM caller_ids c WHERE c.tenant_id=e.tenant_id AND c.is_default AND c.verified LIMIT 1),'')
		FROM extensions e JOIN tenants t ON t.id=e.tenant_id WHERE e.sip_username=$1 AND e.status='active'`, q.Get("endpoint")).Scan(&tenantID, &slug, &cid) != nil {
		return say(w, "hangup")
	}
	dst := q.Get("dst")
	// internal extension
	var user string
	if len(dst) <= 6 && h.D.DB.QueryRow(r.Context(), `SELECT sip_username FROM extensions WHERE tenant_id=$1 AND number=$2 AND status='active'`, tenantID, dst).Scan(&user) == nil {
		return say(w, h.withWake(r.Context(), []string{"dial", "PJSIP/" + user, "30", dst + "@" + slug, "", "internal"}, user)...)
	}
	auth, err := billing.Authorize(r.Context(), h.D.DB, tenantID, dst)
	if err != nil || !auth.Allowed {
		reason := "insufficient_balance"
		if auth != nil {
			reason = auth.Reason
		}
		return say(w, "deny", reason)
	}
	return say(w, "dial", "PJSIP/"+billing.NormalizeBD(dst)+"@carrier", "60", "", strconv.FormatInt(auth.MaxSeconds*1000, 10), "outbound", cid, tenantID)
}

// campaign: what an answered campaign call plays. Query: campaign, call.
func (h *Handler) campaign(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var msg []byte
	var lang, tenantID string
	if h.D.DB.QueryRow(r.Context(), `SELECT c.message, t.language, t.id FROM campaigns c JOIN tenants t ON t.id=c.tenant_id WHERE c.id=$1`, q.Get("campaign")).
		Scan(&msg, &lang, &tenantID) != nil {
		return say(w, "hangup")
	}
	var m struct {
		TTS   map[string]string `json:"tts"`
		Audio string            `json:"audio_key"`
	}
	json.Unmarshal(msg, &m)
	snd := m.Audio
	if snd == "" {
		text := m.TTS[lang]
		if text == "" {
			text = m.TTS["en"]
		}
		snd = TTSKey(r.Context(), h.D.DB, lang, text)
	}
	voiceblast.AttemptResult(r.Context(), h.D.DB, q.Get("call"), "answered_live", "")
	return say(w, "play", snd, "", "")
}

// cdr: posted by the dialplan hangup handler (form or JSON). Rates the call once by call_id.
func (h *Handler) cdr(w http.ResponseWriter, r *http.Request) error {
	var c billing.CDR
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := httpx.Decode(r, &c); err != nil {
			return err
		}
	} else {
		if err := r.ParseForm(); err != nil {
			return httpx.BadRequest("bad form")
		}
		f := r.Form
		c = billing.CDR{CallID: f.Get("call_id"), TenantID: f.Get("tenant_id"), Module: f.Get("module"), Direction: f.Get("direction"),
			Src: f.Get("src"), Dst: f.Get("dst"), Disposition: f.Get("disposition"), RecordingKey: f.Get("recording")}
		c.Billsec, _ = strconv.Atoi(f.Get("billsec"))
		c.AISeconds, _ = strconv.Atoi(f.Get("ai_seconds"))
		dur, _ := strconv.Atoi(f.Get("duration"))
		c.EndedAt = time.Now()
		c.StartedAt = c.EndedAt.Add(-time.Duration(dur) * time.Second)
		if c.Billsec > 0 {
			a := c.EndedAt.Add(-time.Duration(c.Billsec) * time.Second)
			c.AnsweredAt = &a
		}
	}
	if c.Module == "" {
		c.Module = "pbx"
	}
	if c.CallID == "" || c.TenantID == "" {
		return httpx.BadRequest("call_id and tenant_id required")
	}
	var res *billing.RatingResult
	err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var err error
		res, err = billing.RateCDR(r.Context(), tx, c)
		if err != nil {
			return err
		}
		if c.Module == "voiceblast" {
			st := "completed"
			if c.Billsec == 0 {
				st = map[string]string{"BUSY": "busy", "NO ANSWER": "no_answer"}[c.Disposition]
				if st == "" {
					st = "failed"
				}
			}
			if err := voiceblast.AttemptResult(r.Context(), tx, c.CallID, st, r.FormValue("dtmf")); err != nil {
				return err
			}
		}
		if !res.Duplicate {
			return events.Emit(r.Context(), tx, &c.TenantID, "call.ended", map[string]any{"call_id": c.CallID, "module": c.Module,
				"direction": c.Direction, "src": c.Src, "dst": c.Dst, "billsec": c.Billsec, "cost_minor": res.CostMinor, "disposition": c.Disposition})
		}
		return nil
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, res)
	return nil
}

func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TenantID string `json:"tenant_id"`
		Dst      string `json:"dst"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	a, err := billing.Authorize(r.Context(), h.D.DB, in.TenantID, in.Dst)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, a)
	return nil
}

// aiSession lets the AI gateway resolve an AudioSocket session id to its tenant and agent.
func (h *Handler) aiSession(w http.ResponseWriter, r *http.Request) error {
	var tenantID, agentID string
	if err := h.D.DB.QueryRow(r.Context(), `SELECT tenant_id, agent_id FROM ai_call_sessions WHERE id=$1 AND ended_at IS NULL
		AND created_at > now()-interval '4 hours'`, r.PathValue("id")).Scan(&tenantID, &agentID); err != nil {
		return httpx.ErrNotFound
	}
	a, err := ai.Load(r.Context(), h.D.DB, tenantID, agentID)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"tenant_id": tenantID, "agent": a})
	return nil
}

// aiNext: what the dialplan does after the AI leg (AudioSocket) returns. The runtime stored the
// decision on the session: "queue:<id>" for a hand-off, "hangup" when the agent ended the call.
// If the AI leg failed (gateway or runtime down) the caller goes to the agent's hand-off queue,
// so a broken AI never drops a customer.
func (h *Handler) aiNext(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var tenantID, slug, next, status string
	var turns int
	var handoff *string
	err := h.D.DB.QueryRow(ctx, `SELECT s.tenant_id::text, t.slug, s.next_action, s.status, jsonb_array_length(s.turns), a.handoff_queue_id::text
		FROM ai_call_sessions s JOIN tenants t ON t.id=s.tenant_id JOIN ai_agents a ON a.id=s.agent_id WHERE s.id::text=$1`,
		r.URL.Query().Get("session")).Scan(&tenantID, &slug, &next, &status, &turns, &handoff)
	if err != nil {
		return say(w, "hangup")
	}
	if q, ok := strings.CutPrefix(next, "queue:"); ok {
		return say(w, h.target(ctx, tenantID, slug, "queue", q, true)...)
	}
	if next == "" && (status == "failed" || turns <= 1) && handoff != nil {
		return say(w, h.target(ctx, tenantID, slug, "queue", *handoff, true)...)
	}
	return say(w, "hangup")
}

// converse: one AI turn for the AI gateway (after STT; reply text goes to TTS).
func (h *Handler) converse(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TenantID string    `json:"tenant_id"`
		AgentID  string    `json:"agent_id"`
		History  []ai.Turn `json:"history"`
		Message  string    `json:"message"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	a, err := ai.Load(r.Context(), h.D.DB, in.TenantID, in.AgentID)
	if err != nil {
		return err
	}
	if !a.Enabled {
		return httpx.Err(409, "agent_disabled", "AI agent is not published")
	}
	rep, err := ai.Converse(r.Context(), h.D.DB, h.Brain, a, in.History, in.Message)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, rep)
	return nil
}

// ClickToCall rings the agent's extension first, then the dialplan (rt-click2call) dials the customer.
func (a *ARI) ClickToCall(ctx context.Context, tenantID, extUser, to, callerID string, maxSeconds int64) (string, error) {
	callID := fmt.Sprintf("rt-c2c-%s", security.RandomToken(10))
	body, _ := json.Marshal(map[string]any{"variables": map[string]string{
		"RT_CALL_ID": callID, "RT_TENANT": tenantID, "RT_DST": billing.NormalizeBD(to), "RT_CID": callerID,
		"RT_MAX_MS": strconv.FormatInt(maxSeconds*1000, 10), "CHANNEL(hangup_handler_push)": "rt-hangup,s,1(outbound,pbx)"}})
	q := url.Values{"endpoint": {"PJSIP/" + extUser}, "context": {"rt-click2call"}, "extension": {"s"}, "priority": {"1"},
		"callerId": {"Click to call <" + to + ">"}, "timeout": {"30"}, "channelId": {callID}}
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(a.BaseURL, "/")+"/ari/channels?"+q.Encode(), bytes.NewReader(body))
	req.SetBasicAuth(a.User, a.Pass)
	req.Header.Set("Content-Type", "application/json")
	cl := a.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return "", fmt.Errorf("ari originate: http %d", res.StatusCode)
	}
	return callID, nil
}
