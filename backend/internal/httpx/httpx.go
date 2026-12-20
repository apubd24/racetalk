// Package httpx has small HTTP helpers: JSON I/O, typed errors, auth principal, rate limiting, CORS.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type Error struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Msg    string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

func Err(status int, code, msg string) *Error { return &Error{status, code, msg} }

var (
	ErrUnauthorized = Err(401, "unauthorized", "sign in required")
	ErrForbidden    = Err(403, "forbidden", "not allowed")
	ErrNotFound     = Err(404, "not_found", "not found")
)

func BadRequest(msg string) *Error             { return Err(400, "bad_request", msg) }
func Conflict(msg string) *Error               { return Err(409, "conflict", msg) }
func Unprocessable(code, msg string) *Error    { return Err(422, code, msg) }
func PaymentRequired(code, msg string) *Error  { return Err(402, code, msg) }

// H adapts an error-returning handler.
func H(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			var he *Error
			if errors.As(err, &he) {
				JSON(w, he.Status, map[string]any{"error": he})
				return
			}
			slog.Error("handler error", "path", r.URL.Path, "err", err)
			JSON(w, 500, map[string]any{"error": Error{Code: "internal", Msg: "internal error"}})
		}
	}
}

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func Decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return BadRequest("invalid JSON body: " + err.Error())
	}
	return nil
}

func ClientIP(r *http.Request) string {
	if xf := r.Header.Get("X-Forwarded-For"); xf != "" { // set by our nginx only
		return strings.TrimSpace(strings.Split(xf, ",")[0])
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ---------------------------------------------------------------- principal

type Principal struct {
	UserID   string
	TenantID string // empty for platform users
	Role     string
	Name     string
	APIKey   bool
	Scopes   []string
}

func (p *Principal) IsPlatform() bool {
	return p.TenantID == "" && (p.Role == "super_admin" || p.Role == "platform_support")
}

func (p *Principal) HasScope(s string) bool {
	if !p.APIKey {
		return true
	}
	for _, x := range p.Scopes {
		if x == s || x == "*" || (strings.HasSuffix(x, ":*") && strings.HasPrefix(s, strings.TrimSuffix(x, "*"))) {
			return true
		}
	}
	return false
}

type ctxKey int

const principalKey ctxKey = 1

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey).(*Principal)
	return p
}

// Authenticator resolves a bearer credential (JWT or API key) to a principal.
type Authenticator interface {
	Authenticate(ctx context.Context, bearer string) (*Principal, error)
}

// Auth wraps a handler so it requires a principal with one of roles (any role when empty).
func Auth(a Authenticator, roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := r.Header.Get("Authorization")
			tok := strings.TrimPrefix(h, "Bearer ")
			if tok == "" || tok == h {
				tok = ""
				if c, err := r.Cookie("rt_at"); err == nil {
					tok = c.Value
				}
			}
			if tok == "" {
				JSON(w, 401, map[string]any{"error": ErrUnauthorized})
				return
			}
			p, err := a.Authenticate(r.Context(), tok)
			if err != nil {
				JSON(w, 401, map[string]any{"error": ErrUnauthorized})
				return
			}
			if len(roles) > 0 {
				ok := false
				for _, ro := range roles {
					if p.Role == ro {
						ok = true
					}
				}
				if !ok {
					JSON(w, 403, map[string]any{"error": ErrForbidden})
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

// TenantOf returns the tenant the request acts on. Platform users may pass ?tenant_id= (Login as Client).
func TenantOf(r *http.Request) (string, error) {
	p := PrincipalFrom(r.Context())
	if p == nil {
		return "", ErrUnauthorized
	}
	if p.TenantID != "" {
		return p.TenantID, nil
	}
	if p.IsPlatform() {
		if t := r.URL.Query().Get("tenant_id"); t != "" {
			return t, nil
		}
	}
	return "", Err(400, "tenant_required", "tenant context required")
}

// RequireRole checks the principal's role inside a handler. Platform staff pass.
func RequireRole(r *http.Request, roles ...string) error {
	p := PrincipalFrom(r.Context())
	if p == nil {
		return ErrUnauthorized
	}
	if p.IsPlatform() {
		return nil
	}
	for _, ro := range roles {
		if p.Role == ro {
			return nil
		}
	}
	return ErrForbidden
}

func RequireScope(r *http.Request, scope string) error {
	p := PrincipalFrom(r.Context())
	if p == nil {
		return ErrUnauthorized
	}
	if !p.HasScope(scope) {
		return Err(403, "insufficient_scope", "API key lacks scope "+scope)
	}
	return nil
}

// ---------------------------------------------------------------- rate limit (per node; nginx limits at the edge too)

type RateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
}

func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{hits: map[string][]time.Time{}, limit: limit, window: window}
}

func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	cut := now.Add(-rl.window)
	var h []time.Time
	for _, t := range rl.hits[key] {
		if t.After(cut) {
			h = append(h, t)
		}
	}
	if len(h) >= rl.limit {
		rl.hits[key] = h
		return false
	}
	rl.hits[key] = append(h, now)
	return true
}

func (rl *RateLimiter) Wrap(name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rl.Allow(name + "|" + ClientIP(r)) {
			w.Header().Set("Retry-After", "60")
			JSON(w, 429, map[string]any{"error": Err(429, "rate_limited", "too many requests, try again later")})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- middleware

func Logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		if !strings.HasPrefix(r.URL.Path, "/healthz") {
			slog.Info("http", "method", r.Method, "path", r.URL.Path, "status", sw.status, "ms", time.Since(start).Milliseconds())
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		next.ServeHTTP(w, r)
	})
}

func CORS(origins []string, next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range origins {
		allowed[strings.TrimSpace(o)] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && allowed[o] {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			if r.Method == http.MethodOptions {
				w.WriteHeader(204)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
