package airuntime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Audio everywhere in the runtime is signed linear 16-bit little-endian, 8 kHz, mono (what
// Asterisk sends over AudioSocket), so no transcoding happens on the call path.
const sampleRate = 8000

// STT turns one caller utterance into text. langs are the agent's languages in order of preference
// (bn, en); the provider returns the language it heard.
type STT interface {
	Transcribe(ctx context.Context, pcm []byte, langs []string) (text, lang string, err error)
}

// TTS turns reply text into audio.
type TTS interface {
	Synthesize(ctx context.Context, text, lang, voice string) ([]byte, error)
}

var bcp47 = map[string]string{"bn": "bn-BD", "en": "en-US"}
var ttsLang = map[string]string{"bn": "bn-IN", "en": "en-US"} // Google TTS Bangla voices are bn-IN

func httpClient() *http.Client { return &http.Client{Timeout: 20 * time.Second} }

func postJSON(ctx context.Context, cl *http.Client, u string, hdr map[string]string, in, out any) error {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if res.StatusCode != 200 {
		msg := string(data)
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("http %d: %s", res.StatusCode, strings.TrimSpace(msg))
	}
	return json.Unmarshal(data, out)
}

// ---------------------------------------------------------------- Google Cloud Speech / TTS (REST, API key)

type GoogleSTT struct {
	Key   string
	Model string // e.g. "phone_call" or "default"
	HTTP  *http.Client
}

func (g *GoogleSTT) Transcribe(ctx context.Context, pcm []byte, langs []string) (string, string, error) {
	if len(langs) == 0 {
		langs = []string{"bn", "en"}
	}
	primary := bcp47[langs[0]]
	var alt []string
	for _, l := range langs[1:] {
		if c, ok := bcp47[l]; ok {
			alt = append(alt, c)
		}
	}
	cfg := map[string]any{"encoding": "LINEAR16", "sampleRateHertz": sampleRate, "languageCode": primary,
		"alternativeLanguageCodes": alt, "enableAutomaticPunctuation": true}
	if g.Model != "" {
		cfg["model"] = g.Model
	}
	var out struct {
		Results []struct {
			Alternatives []struct {
				Transcript string `json:"transcript"`
			} `json:"alternatives"`
			LanguageCode string `json:"languageCode"`
		} `json:"results"`
	}
	cl := g.HTTP
	if cl == nil {
		cl = httpClient()
	}
	err := postJSON(ctx, cl, "https://speech.googleapis.com/v1p1beta1/speech:recognize?key="+url.QueryEscape(g.Key), nil,
		map[string]any{"config": cfg, "audio": map[string]string{"content": base64.StdEncoding.EncodeToString(pcm)}}, &out)
	if err != nil {
		return "", "", fmt.Errorf("google stt: %w", err)
	}
	var parts []string
	lang := langs[0]
	for _, r := range out.Results {
		if len(r.Alternatives) > 0 {
			parts = append(parts, r.Alternatives[0].Transcript)
		}
		if strings.HasPrefix(strings.ToLower(r.LanguageCode), "en") {
			lang = "en"
		} else if strings.HasPrefix(strings.ToLower(r.LanguageCode), "bn") {
			lang = "bn"
		}
	}
	return strings.TrimSpace(strings.Join(parts, " ")), lang, nil
}

type GoogleTTS struct {
	Key  string
	HTTP *http.Client
}

func (g *GoogleTTS) Synthesize(ctx context.Context, text, lang, voice string) ([]byte, error) {
	v := map[string]string{"languageCode": ttsLang[lang]}
	if v["languageCode"] == "" {
		v["languageCode"] = "en-US"
	}
	if voice != "" && voice != "default" {
		v["name"] = voice
	}
	var out struct {
		AudioContent string `json:"audioContent"`
	}
	cl := g.HTTP
	if cl == nil {
		cl = httpClient()
	}
	err := postJSON(ctx, cl, "https://texttospeech.googleapis.com/v1/text:synthesize?key="+url.QueryEscape(g.Key), nil,
		map[string]any{"input": map[string]string{"text": text}, "voice": v,
			"audioConfig": map[string]any{"audioEncoding": "LINEAR16", "sampleRateHertz": sampleRate}}, &out)
	if err != nil {
		return nil, fmt.Errorf("google tts: %w", err)
	}
	b, err := base64.StdEncoding.DecodeString(out.AudioContent)
	if err != nil {
		return nil, err
	}
	return ToSlin8k(b)
}

// ---------------------------------------------------------------- generic HTTP providers (self-hosted models)

// HTTPSTT posts a WAV file to a self-hosted speech service (for example a Whisper or a Bangla ASR
// server) and expects {"text": "...", "language": "bn"} back.
type HTTPSTT struct {
	URL  string
	Key  string
	HTTP *http.Client
}

func (h *HTTPSTT) Transcribe(ctx context.Context, pcm []byte, langs []string) (string, string, error) {
	u := h.URL
	if len(langs) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "language=" + url.QueryEscape(strings.Join(langs, ","))
	}
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(WAV(pcm)))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "audio/wav")
	if h.Key != "" {
		req.Header.Set("Authorization", "Bearer "+h.Key)
	}
	cl := h.HTTP
	if cl == nil {
		cl = httpClient()
	}
	res, err := cl.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("stt: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", "", fmt.Errorf("stt: http %d", res.StatusCode)
	}
	var out struct {
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", "", err
	}
	lang := out.Language
	if len(lang) > 2 {
		lang = lang[:2]
	}
	if lang == "" && len(langs) > 0 {
		lang = langs[0]
	}
	return strings.TrimSpace(out.Text), lang, nil
}

// HTTPTTS posts {"text","language","voice","sample_rate"} and accepts WAV or raw 8 kHz L16 back.
type HTTPTTS struct {
	URL  string
	Key  string
	HTTP *http.Client
}

func (h *HTTPTTS) Synthesize(ctx context.Context, text, lang, voice string) ([]byte, error) {
	b, _ := json.Marshal(map[string]any{"text": text, "language": lang, "voice": voice, "sample_rate": sampleRate, "format": "wav"})
	req, err := http.NewRequestWithContext(ctx, "POST", h.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.Key != "" {
		req.Header.Set("Authorization", "Bearer "+h.Key)
	}
	cl := h.HTTP
	if cl == nil {
		cl = httpClient()
	}
	res, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tts: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("tts: http %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return ToSlin8k(data)
}

// ---------------------------------------------------------------- offline providers (dev, tests, demos)

// ScriptSTT returns fixed phrases in turn. It lets the whole call path be tested without a speech
// vendor (RT_AI_STT_SCRIPT="hello|what are your prices|bye").
type ScriptSTT struct {
	mu      sync.Mutex
	Phrases []string
	i       int
}

func (s *ScriptSTT) Transcribe(ctx context.Context, pcm []byte, langs []string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Phrases) == 0 {
		return "", "en", nil
	}
	p := s.Phrases[s.i%len(s.Phrases)]
	s.i++
	lang := "en"
	for _, r := range p {
		if r >= 0x0980 && r <= 0x09FF {
			lang = "bn"
			break
		}
	}
	return p, lang, nil
}

// ToneTTS renders text as short beeps (one per word): audible, the right length, no vendor needed.
type ToneTTS struct{}

func (ToneTTS) Synthesize(ctx context.Context, text, lang, voice string) ([]byte, error) {
	n := len(strings.Fields(text))
	if n == 0 {
		return nil, nil
	}
	if n > 40 {
		n = 40
	}
	var out []byte
	for i := 0; i < n; i++ {
		out = append(out, sine(180, 520, -18)...)
		out = append(out, make([]byte, sampleRate*80/1000*2)...)
	}
	return out, nil
}

func sine(ms int, hz, dbfs float64) []byte {
	n := sampleRate * ms / 1000
	amp := math.Pow(10, dbfs/20) * 32767 * math.Sqrt2
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(amp*math.Sin(2*math.Pi*hz*float64(i)/sampleRate))))
	}
	return out
}

// ---------------------------------------------------------------- WAV helpers

// WAV wraps 8 kHz mono L16 in a WAV header.
func WAV(pcm []byte) []byte {
	var b bytes.Buffer
	w := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("RIFF")
	w(uint32(36 + len(pcm)))
	b.WriteString("WAVEfmt ")
	w(uint32(16))
	w(uint16(1))
	w(uint16(1))
	w(uint32(sampleRate))
	w(uint32(sampleRate * 2))
	w(uint16(2))
	w(uint16(16))
	b.WriteString("data")
	w(uint32(len(pcm)))
	b.Write(pcm)
	return b.Bytes()
}

// ToSlin8k accepts a WAV (PCM 16-bit, any rate, mono or stereo) or raw 8 kHz L16 and returns 8 kHz mono L16.
func ToSlin8k(b []byte) ([]byte, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return b, nil // raw L16 already
	}
	var rate uint32
	var ch, bits uint16
	var data []byte
	for p := 12; p+8 <= len(b); {
		id := string(b[p : p+4])
		sz := int(binary.LittleEndian.Uint32(b[p+4:]))
		body := b[p+8 : min(p+8+sz, len(b))]
		switch id {
		case "fmt ":
			if len(body) < 16 {
				return nil, errors.New("bad wav fmt chunk")
			}
			if binary.LittleEndian.Uint16(body[0:]) != 1 {
				return nil, errors.New("wav is not PCM")
			}
			ch = binary.LittleEndian.Uint16(body[2:])
			rate = binary.LittleEndian.Uint32(body[4:])
			bits = binary.LittleEndian.Uint16(body[14:])
		case "data":
			data = body
		}
		p += 8 + sz + sz%2
	}
	if data == nil || bits != 16 || ch == 0 || rate == 0 {
		return nil, errors.New("wav must be 16-bit PCM")
	}
	frames := len(data) / (2 * int(ch))
	mono := make([]int16, frames)
	for i := 0; i < frames; i++ {
		mono[i] = int16(binary.LittleEndian.Uint16(data[i*2*int(ch):])) // left channel
	}
	if rate != sampleRate {
		ratio := float64(rate) / sampleRate
		n := int(float64(frames) / ratio)
		res := make([]int16, n)
		for i := 0; i < n; i++ {
			pos := float64(i) * ratio
			j := int(pos)
			f := pos - float64(j)
			a, c := float64(mono[min(j, frames-1)]), float64(mono[min(j+1, frames-1)])
			res[i] = int16(a + (c-a)*f)
		}
		mono = res
	}
	out := make([]byte, len(mono)*2)
	for i, s := range mono {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out, nil
}
