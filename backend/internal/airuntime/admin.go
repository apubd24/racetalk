package airuntime

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

// AdminHandler serves the AI runtime pages of the Global Admin console and the tenant's
// AI call history. It runs in the API process, not in the runtime.
type AdminHandler struct{ D *app.Deps }

func (h *AdminHandler) Routes(mux *http.ServeMux, wrap, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /admin/v1/ai/runtime", admin(httpx.H(h.get)))
	mux.Handle("PUT /admin/v1/ai/runtime", admin(httpx.H(h.put)))
	mux.Handle("POST /admin/v1/ai/runtime/test", admin(httpx.H(h.test)))
	mux.Handle("GET /admin/v1/ai/sessions", admin(httpx.H(h.adminSessions)))

	mux.Handle("GET /api/v1/ai/sessions", wrap(httpx.H(h.tenantSessions)))
	mux.Handle("GET /api/v1/ai/sessions/{id}", wrap(httpx.H(h.tenantSession)))
	mux.Handle("GET /api/v1/ai/messages", wrap(httpx.H(h.tenantMessages)))
}

func (h *AdminHandler) get(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, keys, at := Load(ctx, h.D.DB, h.D.Sealer)
	set := map[string]bool{}
	for _, k := range SecretKeys {
		set[k] = keys[k] != ""
	}
	var stats struct {
		Active, Today, Transferred, BargeIns int
		AvgSTT, AvgLLM, AvgTTS               float64
	}
	h.D.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='active'),
		count(*) FILTER (WHERE created_at > date_trunc('day', now())),
		count(*) FILTER (WHERE status='transferred' AND created_at > date_trunc('day', now())),
		coalesce(sum(barge_ins) FILTER (WHERE created_at > date_trunc('day', now())),0),
		coalesce(avg(stt_ms_total / greatest(jsonb_array_length(turns)/2,1)) FILTER (WHERE ended_at IS NOT NULL),0),
		coalesce(avg(llm_ms_total / greatest(jsonb_array_length(turns)/2,1)) FILTER (WHERE ended_at IS NOT NULL),0),
		coalesce(avg(tts_ms_total / greatest(jsonb_array_length(turns),1)) FILTER (WHERE ended_at IS NOT NULL),0)
		FROM ai_call_sessions WHERE created_at > now() - interval '7 days'`).
		Scan(&stats.Active, &stats.Today, &stats.Transferred, &stats.BargeIns, &stats.AvgSTT, &stats.AvgLLM, &stats.AvgTTS)
	httpx.JSON(w, 200, map[string]any{"settings": s, "keys_set": set, "updated_at": at, "stats": map[string]any{
		"active": stats.Active, "today": stats.Today, "transferred_today": stats.Transferred, "barge_ins_today": stats.BargeIns,
		"avg_stt_ms": int(stats.AvgSTT), "avg_llm_ms": int(stats.AvgLLM), "avg_tts_ms": int(stats.AvgTTS)},
		"providers": map[string][]string{"stt": {"google", "http", "script"}, "tts": {"google", "http", "tone"}, "llm": {"anthropic", "rules"}}})
	return nil
}

func (h *AdminHandler) put(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Settings Settings          `json:"settings"`
		Keys     map[string]string `json:"keys"` // only the keys being changed; "" clears one
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	s := in.Settings
	okp := func(v string, allowed ...string) bool {
		for _, a := range allowed {
			if v == a {
				return true
			}
		}
		return false
	}
	if !okp(s.STT.Provider, "google", "http", "script") || !okp(s.TTS.Provider, "google", "http", "tone") || !okp(s.LLM.Provider, "anthropic", "rules") {
		return httpx.BadRequest("unknown provider")
	}
	if (s.STT.Provider == "http" && s.STT.URL == "") || (s.TTS.Provider == "http" && s.TTS.URL == "") {
		return httpx.BadRequest("the HTTP provider needs a URL")
	}
	if s.LLM.Effort != "" && !okp(s.LLM.Effort, "low", "medium", "high") {
		return httpx.BadRequest("effort must be low, medium or high")
	}
	v := s.VAD
	if v.EndSilenceMs < 200 || v.EndSilenceMs > 3000 || v.BargeInMs < 60 || v.BargeInMs > 2000 || v.MinSpeechMs < 40 || v.MaxUtterMs < 2000 {
		return httpx.BadRequest("VAD values out of range (end silence 200-3000 ms, barge-in 60-2000 ms)")
	}
	b, _ := json.Marshal(s)
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	ctx := r.Context()
	if _, err := h.D.DB.Exec(ctx, `INSERT INTO platform_settings(key,value,updated_by) VALUES ('ai.runtime',$1,$2)
		ON CONFLICT (key) DO UPDATE SET value=$1, updated_at=now(), updated_by=$2`, b, actor); err != nil {
		return err
	}
	for k, val := range in.Keys {
		valid := false
		for _, sk := range SecretKeys {
			valid = valid || sk == k
		}
		if !valid {
			return httpx.BadRequest("unknown key " + k)
		}
		var sealed []byte
		if val != "" {
			sealed = h.D.Sealer.Seal(val)
		}
		if _, err := h.D.DB.Exec(ctx, `INSERT INTO platform_settings(key,secret,updated_by) VALUES ($1,$2,$3)
			ON CONFLICT (key) DO UPDATE SET secret=$2, updated_at=now(), updated_by=$3`, k, sealed, actor); err != nil {
			return err
		}
	}
	h.D.DB.Exec(ctx, `INSERT INTO audit_log(actor_id,action,detail,ip) VALUES ($1,'ai.runtime.update',jsonb_build_object('stt',$2::text,'tts',$3::text,'llm',$4::text),$5)`,
		actor, s.STT.Provider, s.TTS.Provider, s.LLM.Provider, httpx.ClientIP(r))
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// test synthesises a short phrase in each language, then transcribes it back.
func (h *AdminHandler) test(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	s, keys, _ := Load(ctx, h.D.DB, h.D.Sealer)
	p := Build(s, keys, nil)
	out := []map[string]any{}
	for _, c := range []struct{ lang, text string }{{"bn", "রেসটক পরীক্ষা। আপনার কলের জন্য ধন্যবাদ।"}, {"en", "raceTalk test. Thank you for calling."}} {
		res := map[string]any{"language": c.lang}
		t0 := time.Now()
		audio, err := p.TTS.Synthesize(ctx, c.text, c.lang, "")
		res["tts_ms"] = time.Since(t0).Milliseconds()
		if err != nil {
			res["error"] = "TTS: " + err.Error()
			out = append(out, res)
			continue
		}
		res["audio_seconds"] = float64(len(audio)) / 2 / sampleRate
		if s.STT.Provider != "script" {
			t1 := time.Now()
			txt, lang, err := p.STT.Transcribe(ctx, audio, []string{c.lang})
			res["stt_ms"] = time.Since(t1).Milliseconds()
			if err != nil {
				res["error"] = "STT: " + err.Error()
			} else {
				res["heard"], res["heard_language"] = txt, lang
			}
		}
		out = append(out, res)
	}
	httpx.JSON(w, 200, map[string]any{"providers": p.Name, "results": out})
	return nil
}

func (h *AdminHandler) adminSessions(w http.ResponseWriter, r *http.Request) error {
	status := r.URL.Query().Get("status")
	rows, err := h.D.DB.Query(r.Context(), `SELECT s.id::text, t.name, a.name, s.status, s.gateway, s.language, jsonb_array_length(s.turns),
		s.barge_ins, s.end_reason, s.next_action, s.created_at, s.ended_at, s.caller
		FROM ai_call_sessions s JOIN tenants t ON t.id=s.tenant_id JOIN ai_agents a ON a.id=s.agent_id
		WHERE ($1='' OR s.status=$1) ORDER BY s.created_at DESC LIMIT 200`, status)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, tenant, agent, st, gw, lang, reason, next string
		var turns, barge int
		var created time.Time
		var ended *time.Time
		var caller *string
		if err := rows.Scan(&id, &tenant, &agent, &st, &gw, &lang, &turns, &barge, &reason, &next, &created, &ended, &caller); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "tenant": tenant, "agent": agent, "status": st, "gateway": gw, "language": lang,
			"turns": turns, "barge_ins": barge, "end_reason": reason, "next_action": next, "created_at": created, "ended_at": ended, "caller": caller})
	}
	httpx.JSON(w, 200, map[string]any{"sessions": out})
	return nil
}

func (h *AdminHandler) tenantSessions(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT s.id::text, a.name, s.status, s.language, jsonb_array_length(s.turns), s.end_reason,
		s.created_at, s.ended_at, coalesce(s.caller,'') FROM ai_call_sessions s JOIN ai_agents a ON a.id=s.agent_id
		WHERE s.tenant_id=$1 ORDER BY s.created_at DESC LIMIT 100`, t)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, agent, st, lang, reason, caller string
		var turns int
		var created time.Time
		var ended *time.Time
		if err := rows.Scan(&id, &agent, &st, &lang, &turns, &reason, &created, &ended, &caller); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "agent": agent, "status": st, "language": lang, "turns": turns, "end_reason": reason,
			"created_at": created, "ended_at": ended, "caller": caller})
	}
	httpx.JSON(w, 200, map[string]any{"sessions": out})
	return nil
}

func (h *AdminHandler) tenantSession(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var turns []byte
	var st, reason string
	if err := h.D.DB.QueryRow(r.Context(), `SELECT turns, status, end_reason FROM ai_call_sessions WHERE id::text=$1 AND tenant_id=$2`,
		r.PathValue("id"), t).Scan(&turns, &st, &reason); err != nil {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"status": st, "end_reason": reason, "turns": json.RawMessage(turns)})
	return nil
}

func (h *AdminHandler) tenantMessages(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id::text, caller_name, phone, message, created_at FROM ai_messages_taken
		WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 200`, t)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, phone, msg string
		var at time.Time
		if err := rows.Scan(&id, &name, &phone, &msg, &at); err != nil {
			return err
		}
		out = append(out, map[string]any{"id": id, "caller_name": name, "phone": phone, "message": msg, "created_at": at})
	}
	httpx.JSON(w, 200, map[string]any{"messages": out})
	return nil
}
