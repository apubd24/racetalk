package captcha

import (
	"encoding/json"
	"net/http"

	"github.com/apubd24/racetalk/backend/internal/httpx"
)

// Routes: the public config for the signup page and the Global Admin settings.
func (s *Service) Routes(mux *http.ServeMux, admin func(http.HandlerFunc) http.Handler) {
	mux.HandleFunc("GET /public/v1/captcha", httpx.H(func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Cache-Control", "no-store")
		httpx.JSON(w, 200, s.Public(r.Context()))
		return nil
	}))
	mux.Handle("GET /admin/v1/signup/captcha", admin(httpx.H(s.adminGet)))
	mux.Handle("PUT /admin/v1/signup/captcha", admin(httpx.H(s.adminPut)))
}

func (s *Service) adminGet(w http.ResponseWriter, r *http.Request) error {
	c, secret := s.Load(r.Context())
	var passed, blocked int
	s.DB.QueryRow(r.Context(), `SELECT count(*) FILTER (WHERE ok), count(*) FILTER (WHERE NOT ok)
		FROM captcha_events WHERE created_at > now() - interval '24 hours'`).Scan(&passed, &blocked)
	httpx.JSON(w, 200, map[string]any{"config": c, "secret_set": secret != "", "providers": Providers,
		"last_24h": map[string]int{"passed": passed, "blocked": blocked}})
	return nil
}

func (s *Service) adminPut(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Config
		Secret *string `json:"secret"` // nil = keep, "" = clear
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	c := in.Config
	ok := false
	for _, p := range Providers {
		ok = ok || p == c.Provider
	}
	if !ok {
		return httpx.BadRequest("unknown provider")
	}
	_, secret := s.Load(r.Context())
	if in.Secret != nil {
		secret = *in.Secret
	}
	switch c.Provider {
	case "turnstile", "hcaptcha", "recaptcha":
		if c.SiteKey == "" || secret == "" {
			return httpx.BadRequest("this provider needs a site key and a secret key")
		}
	case "builtin":
		if c.PowBits == 0 {
			c.PowBits = 18
		}
		if c.PowBits < 10 || c.PowBits > 26 {
			return httpx.BadRequest("difficulty must be 10 to 26 bits")
		}
	}
	if c.MinScore < 0 || c.MinScore > 1 {
		return httpx.BadRequest("minimum score must be between 0 and 1")
	}
	var actor *string
	if p := httpx.PrincipalFrom(r.Context()); p != nil && p.UserID != "" {
		actor = &p.UserID
	}
	b, _ := json.Marshal(c)
	ctx := r.Context()
	if _, err := s.DB.Exec(ctx, `INSERT INTO platform_settings(key,value,updated_by) VALUES ('signup.captcha',$1,$2)
		ON CONFLICT (key) DO UPDATE SET value=$1, updated_at=now(), updated_by=$2`, b, actor); err != nil {
		return err
	}
	if in.Secret != nil {
		var sealed []byte
		if *in.Secret != "" {
			sealed = s.Sealer.Seal(*in.Secret)
		}
		if _, err := s.DB.Exec(ctx, `INSERT INTO platform_settings(key,secret,updated_by) VALUES ('captcha.secret',$1,$2)
			ON CONFLICT (key) DO UPDATE SET secret=$1, updated_at=now(), updated_by=$2`, sealed, actor); err != nil {
			return err
		}
	}
	s.DB.Exec(ctx, `INSERT INTO audit_log(actor_id,action,detail,ip) VALUES ($1,'signup.captcha.update',jsonb_build_object('provider',$2::text),$3)`,
		actor, c.Provider, httpx.ClientIP(r))
	s.Forget()
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}
