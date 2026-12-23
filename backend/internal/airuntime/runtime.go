// Package airuntime is the AI Voice Agent Runtime: it owns AI call sessions and runs each turn
// (speech-to-text, LLM with retrieval over the tenant's knowledge base and tool calling,
// text-to-speech). The AI Media Gateway (package mediagw) calls it for every utterance; the
// runtime never touches the live audio stream itself, so each side scales on its own.
//
// Providers are chosen in Global Admin > AI runtime: Google Cloud Speech/TTS, any self-hosted
// HTTP speech service, or offline script/tone providers for tests; Claude or the rules brain.
package airuntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/mediagw"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Runtime struct {
	DB     *pgxpool.Pool
	Sealer *security.Sealer
	Token  string

	mu       sync.Mutex
	settings Settings
	prov     Providers
	loadedAt time.Time
	version  time.Time
	cache    map[string][]byte // TTS cache (greetings, fixed phrases)
}

func New(pool *pgxpool.Pool, sealer *security.Sealer, token string) *Runtime {
	return &Runtime{DB: pool, Sealer: sealer, Token: token, cache: map[string][]byte{}}
}

// current returns providers, rebuilding them when the settings changed (checked every 15 s).
func (rt *Runtime) current(ctx context.Context) (Settings, Providers) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.prov.STT != nil && time.Since(rt.loadedAt) < 15*time.Second {
		return rt.settings, rt.prov
	}
	s, keys, ver := Load(ctx, rt.DB, rt.Sealer)
	if rt.prov.STT == nil || !ver.Equal(rt.version) {
		rt.prov = Build(s, keys, rt)
		rt.cache = map[string][]byte{}
		slog.Info("ai runtime providers", "stt", rt.prov.Name["stt"], "tts", rt.prov.Name["tts"], "llm", rt.prov.Name["llm"])
	}
	rt.settings, rt.version, rt.loadedAt = s, ver, time.Now()
	return s, rt.prov
}

// UseProviders pins providers (tests).
func (rt *Runtime) UseProviders(s Settings, p Providers) {
	rt.mu.Lock()
	rt.settings, rt.prov, rt.loadedAt = s, p, time.Now().Add(24*time.Hour)
	rt.mu.Unlock()
}

func (rt *Runtime) speak(ctx context.Context, p Providers, a *ai.Agent, text, lang string, cache bool) ([]byte, time.Duration, error) {
	if strings.TrimSpace(text) == "" {
		return nil, 0, nil
	}
	voice := a.Voice
	key := lang + "|" + voice + "|" + text
	if cache {
		rt.mu.Lock()
		b, ok := rt.cache[key]
		rt.mu.Unlock()
		if ok {
			return b, 0, nil
		}
	}
	t0 := time.Now()
	audio, err := p.TTS.Synthesize(ctx, text, lang, voice)
	if err != nil {
		return nil, time.Since(t0), err
	}
	if cache {
		rt.mu.Lock()
		if len(rt.cache) > 500 {
			rt.cache = map[string][]byte{}
		}
		rt.cache[key] = audio
		rt.mu.Unlock()
	}
	return audio, time.Since(t0), nil
}

func langOf(text, fallback string) string {
	for _, r := range text {
		if r >= 0x0980 && r <= 0x09FF {
			return "bn"
		}
	}
	if strings.TrimSpace(text) == "" {
		return fallback
	}
	return "en"
}

// ---------------------------------------------------------------- sessions

type session struct {
	ID         string
	TenantID   string
	AgentID    string
	Status     string
	Turns      []ai.Turn
	Language   string
	NextAction string
}

func (rt *Runtime) load(ctx context.Context, id string) (*session, *ai.Agent, error) {
	var s session
	var turns []byte
	err := rt.DB.QueryRow(ctx, `SELECT id::text, tenant_id::text, agent_id::text, status, turns, language, next_action FROM ai_call_sessions
		WHERE id::text=$1 AND created_at > now() - interval '6 hours'`, id).Scan(&s.ID, &s.TenantID, &s.AgentID, &s.Status, &turns, &s.Language, &s.NextAction)
	if err != nil {
		return nil, nil, httpx.ErrNotFound
	}
	json.Unmarshal(turns, &s.Turns)
	a, err := ai.Load(ctx, rt.DB, s.TenantID, s.AgentID)
	if err != nil {
		return nil, nil, err
	}
	return &s, a, nil
}

type ctxKey struct{}

func sessionFrom(ctx context.Context) *session {
	s, _ := ctx.Value(ctxKey{}).(*session)
	return s
}

// Run implements ai.ToolRunner for tools that need data during a turn.
func (rt *Runtime) Run(ctx context.Context, a *ai.Agent, name string, in map[string]any) (string, error) {
	str := func(k string) string { v, _ := in[k].(string); return strings.TrimSpace(v) }
	switch name {
	case "business_hours":
		if h, ok := a.Persona["hours"].(string); ok && h != "" {
			return h, nil
		}
		return "Office hours are not configured. Offer to take a message.", nil
	case "faq_lookup":
		kb, err := ai.Retrieve(ctx, rt.DB, a.TenantID, a.ID, str("question"), 3)
		if err != nil {
			return "", err
		}
		if len(kb) == 0 {
			return "No matching company information. Do not guess; offer to connect the team.", nil
		}
		return strings.Join(kb, "\n"), nil
	case "take_message":
		if str("message") == "" {
			return "", fmt.Errorf("message is empty; ask the caller what the message is")
		}
		var sid *string
		if s := sessionFrom(ctx); s != nil {
			sid = &s.ID
		}
		err := db.InTx(ctx, rt.DB, func(tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, `INSERT INTO ai_messages_taken(tenant_id,session_id,caller_name,phone,message) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
				a.TenantID, sid, str("name"), str("phone"), str("message")).Scan(&id); err != nil {
				return err
			}
			return events.Emit(ctx, tx, &a.TenantID, "ai.message_taken", map[string]any{"id": id, "agent": a.Name,
				"caller_name": str("name"), "phone": str("phone"), "message": str("message")})
		})
		if err != nil {
			return "", err
		}
		return "Message saved. Tell the caller the team will call back.", nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// ---------------------------------------------------------------- HTTP API for the media gateway

func (rt *Runtime) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/sessions/{id}/start", rt.guard(rt.start))
	mux.HandleFunc("POST /v1/sessions/{id}/turn", rt.guard(rt.turn))
	mux.HandleFunc("POST /v1/sessions/{id}/end", rt.guard(rt.end))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := rt.DB.Ping(r.Context()); err != nil {
			http.Error(w, "db", 503)
			return
		}
		w.Write([]byte("ready"))
	})
	return httpx.Logging(mux)
}

func (rt *Runtime) guard(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return httpx.H(func(w http.ResponseWriter, r *http.Request) error {
		if rt.Token == "" || !security.ConstantTimeEqual(r.Header.Get("X-Internal-Token"), rt.Token) {
			return httpx.ErrUnauthorized
		}
		return fn(w, r)
	})
}

func (rt *Runtime) saveTurns(ctx context.Context, s *session, add []ai.Turn, sttMs, llmMs, ttsMs int64) {
	s.Turns = append(s.Turns, add...)
	b, _ := json.Marshal(s.Turns)
	rt.DB.Exec(ctx, `UPDATE ai_call_sessions SET turns=$2, language=$3, next_action=$4, stt_ms_total=stt_ms_total+$5,
		llm_ms_total=llm_ms_total+$6, tts_ms_total=tts_ms_total+$7, last_activity_at=now() WHERE id::text=$1`,
		s.ID, b, s.Language, s.NextAction, sttMs, llmMs, ttsMs)
}

func (rt *Runtime) start(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, a, err := rt.load(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if s.Status != "active" {
		return httpx.Conflict("session already ended")
	}
	if !a.Enabled {
		return httpx.Err(409, "agent_disabled", "AI agent is not published")
	}
	var in struct {
		Gateway string `json:"gateway"`
	}
	httpx.Decode(r, &in)
	rt.DB.Exec(ctx, `UPDATE ai_call_sessions SET gateway=$2, last_activity_at=now() WHERE id::text=$1`, s.ID, in.Gateway)
	set, p := rt.current(ctx)
	lang := "bn"
	if len(a.Languages) > 0 {
		lang = a.Languages[0]
	}
	rep, err := ai.Converse(ctx, rt.DB, p.Brain, a, nil, "")
	if err != nil {
		return err
	}
	audio, ttsDur, err := rt.speak(ctx, p, a, rep.Text, langOf(rep.Text, lang), true)
	if err != nil {
		return httpx.Err(502, "tts_failed", err.Error())
	}
	s.Language = lang
	rt.saveTurns(ctx, s, []ai.Turn{{Role: "agent", Text: rep.Text}}, 0, 0, ttsDur.Milliseconds())
	httpx.JSON(w, 200, mediagw.StartResp{Text: rep.Text, Audio: audio, MaxSeconds: a.MaxSeconds, Language: lang, VAD: &set.VAD})
	return nil
}

func (rt *Runtime) turn(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, a, err := rt.load(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if s.Status != "active" {
		return httpx.Conflict("session already ended")
	}
	pcm, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return err
	}
	_, p := rt.current(ctx)
	ctx = context.WithValue(ctx, ctxKey{}, s)

	t0 := time.Now()
	text, lang, err := p.STT.Transcribe(ctx, pcm, a.Languages)
	sttMs := time.Since(t0).Milliseconds()
	if err != nil {
		slog.Warn("stt failed", "session", s.ID, "err", err)
		return httpx.Err(502, "stt_failed", err.Error())
	}
	if text == "" {
		rt.saveTurns(ctx, s, nil, sttMs, 0, 0)
		httpx.JSON(w, 200, mediagw.TurnResp{Action: "none"})
		return nil
	}
	if lang != "" {
		s.Language = lang
	}
	t1 := time.Now()
	rep, err := ai.Converse(ctx, rt.DB, p.Brain, a, s.Turns, text)
	llmMs := time.Since(t1).Milliseconds()
	if err != nil {
		return err
	}
	out := mediagw.TurnResp{Transcript: text, Text: rep.Text, Action: rep.Action.Kind}
	switch rep.Action.Kind {
	case "transfer":
		if a.HandoffQueue != nil {
			s.NextAction = "queue:" + *a.HandoffQueue
			out.End = true
		} else {
			// nobody to transfer to: keep the caller with the agent and offer a message instead
			out.Action = "none"
			if langOf(text, s.Language) == "bn" {
				out.Text = "দুঃখিত, এই মুহূর্তে কেউ ফ্রি নেই। আমি কি আপনার জন্য একটি মেসেজ রেখে দেব?"
			} else {
				out.Text = "Sorry, nobody is free right now. May I take a message for the team?"
			}
		}
	case "end_call":
		s.NextAction = "hangup"
		out.End = true
	}
	// take_message is stored by the tool runner (Run) during the turn; nothing more to do here.
	audio, ttsDur, err := rt.speak(ctx, p, a, out.Text, langOf(out.Text, s.Language), false)
	if err != nil {
		return httpx.Err(502, "tts_failed", err.Error())
	}
	out.Audio = audio
	rt.saveTurns(ctx, s, []ai.Turn{{Role: "caller", Text: text}, {Role: "agent", Text: out.Text}}, sttMs, llmMs, ttsDur.Milliseconds())
	httpx.JSON(w, 200, out)
	return nil
}

func (rt *Runtime) end(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Reason   string `json:"reason"`
		Seconds  int    `json:"seconds"`
		BargeIns int    `json:"barge_ins"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	_, err := rt.DB.Exec(r.Context(), `UPDATE ai_call_sessions SET
		status = CASE WHEN $2='runtime_error' THEN 'failed' WHEN next_action LIKE 'queue:%' THEN 'transferred' ELSE 'ended' END,
		end_reason=$2, barge_ins=$3, ended_at=now(), last_activity_at=now() WHERE id::text=$1 AND status='active'`,
		r.PathValue("id"), in.Reason, in.BargeIns)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

// SweepIdle closes sessions whose gateway disappeared (no activity for the idle timeout).
func (rt *Runtime) SweepIdle(ctx context.Context) error {
	s, _ := rt.current(ctx)
	idle := s.IdleTimeoutSecs
	if idle <= 0 {
		idle = 600
	}
	_, err := rt.DB.Exec(ctx, `UPDATE ai_call_sessions SET status='failed', end_reason='idle_timeout', ended_at=now()
		WHERE status='active' AND last_activity_at < now() - make_interval(secs => $1)`, idle)
	return err
}
