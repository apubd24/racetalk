// Package captcha protects website signup from bots.
//
// Providers (chosen in Global Admin > Signups > Signup protection):
//   - builtin:   proof of work in the browser (no account or keys needed; default outside local/test)
//   - turnstile: Cloudflare Turnstile
//   - hcaptcha:  hCaptcha
//   - recaptcha: Google reCAPTCHA v2 or v3 (v3 uses MinScore)
//   - off:       no check (local development and tests)
//
// The site key is public; the secret key is stored sealed in platform_settings ("captcha.secret").
package captcha

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/bits"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/security"
)

var Providers = []string{"off", "builtin", "turnstile", "hcaptcha", "recaptcha"}

// VerifyURLs of the hosted providers; tests replace them.
var VerifyURLs = map[string]string{
	"turnstile": "https://challenges.cloudflare.com/turnstile/v0/siteverify",
	"hcaptcha":  "https://api.hcaptcha.com/siteverify",
	"recaptcha": "https://www.google.com/recaptcha/api/siteverify",
}

type Config struct {
	Provider string  `json:"provider"`
	SiteKey  string  `json:"site_key"`
	MinScore float64 `json:"min_score"` // reCAPTCHA v3 only, 0 = ignore
	PowBits  int     `json:"pow_bits"`  // builtin: leading zero bits (18 ≈ 0.3-1 s on a phone)
}

type Service struct {
	DB     db.Querier
	Sealer *security.Sealer
	Key    []byte // HMAC key for builtin challenges
	Env    string
	HTTP   *http.Client

	mu     sync.Mutex
	cached *Config
	secret string
	at     time.Time
}

var (
	ErrRequired = errors.New("please complete the check that you are not a robot")
	ErrFailed   = errors.New("the robot check failed; please try again")
)

// Defaults: off for local/test so development and tests need nothing; builtin elsewhere so a
// fresh production install is protected before anyone opens the console.
func (s *Service) Defaults() Config {
	c := Config{Provider: os.Getenv("RT_CAPTCHA_PROVIDER"), SiteKey: os.Getenv("RT_CAPTCHA_SITE_KEY"), PowBits: 18}
	if c.Provider == "" {
		c.Provider = "builtin"
		if s.Env == "local" || s.Env == "test" {
			c.Provider = "off"
		}
	}
	return c
}

// Load returns the active config and secret (cached for 10 s).
func (s *Service) Load(ctx context.Context) (Config, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil && time.Since(s.at) < 10*time.Second {
		return *s.cached, s.secret
	}
	c := s.Defaults()
	secret := os.Getenv("RT_CAPTCHA_SECRET")
	var raw []byte
	var sealed []byte
	if s.DB.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key='signup.captcha'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &c)
	}
	if s.DB.QueryRow(ctx, `SELECT secret FROM platform_settings WHERE key='captcha.secret' AND secret IS NOT NULL`).Scan(&sealed) == nil {
		if v, err := s.Sealer.Open(sealed); err == nil && v != "" {
			secret = v
		}
	}
	if c.PowBits < 10 || c.PowBits > 26 {
		c.PowBits = 18
	}
	s.cached, s.secret, s.at = &c, secret, time.Now()
	return c, secret
}

// Forget drops the cache after an admin change.
func (s *Service) Forget() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// Public is what the signup page needs to show the check.
func (s *Service) Public(ctx context.Context) map[string]any {
	c, _ := s.Load(ctx)
	out := map[string]any{"provider": c.Provider}
	switch c.Provider {
	case "builtin":
		out["challenge"] = s.Challenge(c.PowBits, 10*time.Minute)
		out["bits"] = c.PowBits
	case "turnstile", "hcaptcha", "recaptcha":
		out["site_key"] = c.SiteKey
	}
	return out
}

// Challenge returns "<payload>.<mac>"; payload = nonce(16) | expiry(8) | bits(1).
func (s *Service) Challenge(bitsN int, ttl time.Duration) string {
	p := make([]byte, 25)
	rand.Read(p[:16])
	binary.BigEndian.PutUint64(p[16:24], uint64(time.Now().Add(ttl).Unix()))
	p[24] = byte(bitsN)
	enc := base64.RawURLEncoding.EncodeToString(p)
	return enc + "." + s.mac(enc)
}

func (s *Service) mac(v string) string {
	m := hmac.New(sha256.New, s.Key)
	m.Write([]byte("captcha:" + v))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}

// LeadingZeroBits of sha256(challenge + ":" + counter).
func LeadingZeroBits(challenge, counter string) int {
	sum := sha256.Sum256([]byte(challenge + ":" + counter))
	n := 0
	for _, b := range sum {
		if b == 0 {
			n += 8
			continue
		}
		n += bits.LeadingZeros8(b)
		break
	}
	return n
}

// Solve finds a counter (used by tests and as a reference for the browser code).
func Solve(challenge string, bitsN int) string {
	for i := 0; ; i++ {
		c := strconv.Itoa(i)
		if LeadingZeroBits(challenge, c) >= bitsN {
			return c
		}
	}
}

// Verify checks a token from the signup form. action is the reCAPTCHA v3 action ("signup").
func (s *Service) Verify(ctx context.Context, token, ip string) error {
	c, secret := s.Load(ctx)
	if c.Provider == "off" || c.Provider == "" {
		return nil
	}
	err := s.verify(ctx, c, secret, strings.TrimSpace(token), ip)
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	s.DB.Exec(ctx, `INSERT INTO captcha_events(provider,ok,reason,ip) VALUES ($1,$2,$3,$4)`, c.Provider, err == nil, reason, ip)
	if err != nil {
		if token == "" {
			return ErrRequired
		}
		return ErrFailed
	}
	return nil
}

func (s *Service) verify(ctx context.Context, c Config, secret, token, ip string) error {
	if token == "" {
		return errors.New("missing token")
	}
	if c.Provider == "builtin" {
		return s.verifyBuiltin(ctx, token)
	}
	if secret == "" {
		return errors.New("secret key not set")
	}
	form := url.Values{"secret": {secret}, "response": {token}}
	if ip != "" {
		form.Set("remoteip", ip)
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", VerifyURLs[c.Provider], strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return errors.New("provider unreachable")
	}
	defer resp.Body.Close()
	var out struct {
		Success bool     `json:"success"`
		Score   *float64 `json:"score"`
		Codes   []string `json:"error-codes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return errors.New("bad provider answer")
	}
	if !out.Success {
		return errors.New("rejected: " + strings.Join(out.Codes, ","))
	}
	if c.MinScore > 0 && out.Score != nil && *out.Score < c.MinScore {
		return errors.New("score too low")
	}
	return nil
}

// builtin token = "<challenge>:<counter>"
func (s *Service) verifyBuiltin(ctx context.Context, token string) error {
	i := strings.LastIndexByte(token, ':')
	if i < 0 {
		return errors.New("malformed")
	}
	ch, counter := token[:i], token[i+1:]
	dot := strings.IndexByte(ch, '.')
	if dot < 0 || !hmac.Equal([]byte(s.mac(ch[:dot])), []byte(ch[dot+1:])) {
		return errors.New("bad challenge")
	}
	p, err := base64.RawURLEncoding.DecodeString(ch[:dot])
	if err != nil || len(p) != 25 {
		return errors.New("bad challenge")
	}
	exp := time.Unix(int64(binary.BigEndian.Uint64(p[16:24])), 0)
	if time.Now().After(exp) {
		return errors.New("expired")
	}
	if len(counter) > 12 || LeadingZeroBits(ch, counter) < int(p[24]) {
		return errors.New("not solved")
	}
	tag, err := s.DB.Exec(ctx, `INSERT INTO captcha_nonces(nonce,expires_at) VALUES ($1,$2) ON CONFLICT DO NOTHING`,
		base64.RawURLEncoding.EncodeToString(p[:16]), exp)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("already used")
	}
	return nil
}

// Prune removes used nonces and old events.
func (s *Service) Prune(ctx context.Context) {
	s.DB.Exec(ctx, `DELETE FROM captcha_nonces WHERE expires_at < now()`)
	s.DB.Exec(ctx, `DELETE FROM captcha_events WHERE created_at < now() - interval '90 days'`)
}
