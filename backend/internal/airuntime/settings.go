package airuntime

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/mediagw"
	"github.com/apubd24/racetalk/backend/internal/security"
)

// Settings are edited in Global Admin > AI runtime and stored in platform_settings ("ai.runtime").
// Provider keys are stored sealed in their own rows (ai.stt.key, ai.tts.key, ai.llm.key).
type Settings struct {
	STT struct {
		Provider string `json:"provider"` // google | http | script
		URL      string `json:"url"`      // http provider endpoint
		Model    string `json:"model"`    // google: phone_call | default
	} `json:"stt"`
	TTS struct {
		Provider string `json:"provider"` // google | http | tone
		URL      string `json:"url"`
		VoiceBN  string `json:"voice_bn"`
		VoiceEN  string `json:"voice_en"`
	} `json:"tts"`
	LLM struct {
		Provider string `json:"provider"` // anthropic | rules
		Model    string `json:"model"`
		Effort   string `json:"effort"` // low | medium | high
	} `json:"llm"`
	VAD             mediagw.VADConfig `json:"vad"`
	RAGChunks       int               `json:"rag_chunks"`
	IdleTimeoutSecs int               `json:"idle_timeout_secs"`
}

var SecretKeys = []string{"ai.stt.key", "ai.tts.key", "ai.llm.key"}

// Defaults come from the environment so a fresh install works before anyone opens the console.
func Defaults() Settings {
	var s Settings
	s.STT.Provider = envOr("AI_STT_PROVIDER", "script")
	s.STT.URL = os.Getenv("AI_STT_URL")
	s.STT.Model = envOr("AI_STT_MODEL", "phone_call")
	s.TTS.Provider = envOr("AI_TTS_PROVIDER", "tone")
	s.TTS.URL = os.Getenv("AI_TTS_URL")
	s.LLM.Provider = envOr("AI_LLM_PROVIDER", "rules")
	s.LLM.Model = envOr("AI_LLM_MODEL", "claude-opus-5-5")
	s.LLM.Effort = envOr("AI_LLM_EFFORT", "low")
	s.VAD = mediagw.DefaultVAD()
	s.RAGChunks = 4
	s.IdleTimeoutSecs = 600
	return s
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// Load reads the settings and unsealed provider keys. Missing values fall back to Defaults.
func Load(ctx context.Context, q db.Querier, sealer *security.Sealer) (Settings, map[string]string, time.Time) {
	s := Defaults()
	var raw []byte
	var at time.Time
	if err := q.QueryRow(ctx, `SELECT value, updated_at FROM platform_settings WHERE key='ai.runtime'`).Scan(&raw, &at); err == nil {
		json.Unmarshal(raw, &s)
	}
	if s.RAGChunks <= 0 {
		s.RAGChunks = 4
	}
	if s.VAD.EndSilenceMs == 0 {
		s.VAD = mediagw.DefaultVAD()
	}
	keys := map[string]string{
		"ai.stt.key": os.Getenv("AI_STT_KEY"), "ai.tts.key": os.Getenv("AI_TTS_KEY"), "ai.llm.key": "",
	}
	rows, err := q.Query(ctx, `SELECT key, secret, updated_at FROM platform_settings WHERE key = ANY($1) AND secret IS NOT NULL`, SecretKeys)
	if err == nil {
		for rows.Next() {
			var k string
			var sec []byte
			var t time.Time
			if rows.Scan(&k, &sec, &t) == nil {
				if v, err := sealer.Open(sec); err == nil && v != "" {
					keys[k] = v
				}
				if t.After(at) {
					at = t
				}
			}
		}
		rows.Close()
	}
	return s, keys, at
}

// Providers built from one settings version.
type Providers struct {
	STT   STT
	TTS   TTS
	Brain ai.Brain // nil = rules brain
	Name  map[string]string
}

func Build(s Settings, keys map[string]string, tools ai.ToolRunner) Providers {
	p := Providers{Name: map[string]string{"stt": s.STT.Provider, "tts": s.TTS.Provider, "llm": s.LLM.Provider}}
	switch s.STT.Provider {
	case "google":
		p.STT = &GoogleSTT{Key: keys["ai.stt.key"], Model: s.STT.Model}
	case "http":
		p.STT = &HTTPSTT{URL: s.STT.URL, Key: keys["ai.stt.key"]}
	default:
		var phrases []string
		if v := os.Getenv("RT_AI_STT_SCRIPT"); v != "" {
			phrases = strings.Split(v, "|")
		}
		p.STT = &ScriptSTT{Phrases: phrases}
		p.Name["stt"] = "script"
	}
	switch s.TTS.Provider {
	case "google":
		p.TTS = &GoogleTTS{Key: keys["ai.tts.key"]}
	case "http":
		p.TTS = &HTTPTTS{URL: s.TTS.URL, Key: keys["ai.tts.key"]}
	default:
		p.TTS = ToneTTS{}
		p.Name["tts"] = "tone"
	}
	if s.LLM.Provider == "anthropic" {
		opts := []option.RequestOption{option.WithMaxRetries(1)}
		if k := keys["ai.llm.key"]; k != "" {
			opts = append(opts, option.WithAPIKey(k))
		}
		effort := anthropic.BetaOutputConfigEffort(s.LLM.Effort)
		if effort == "" {
			effort = anthropic.BetaOutputConfigEffortLow
		}
		p.Brain = &ai.ClaudeBrain{Client: anthropic.NewClient(opts...), Model: s.LLM.Model, Effort: effort, Tools: tools}
	} else {
		p.Name["llm"] = "rules"
	}
	return p
}
