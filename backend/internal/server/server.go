// Package server wires every module into one HTTP handler plus background workers.
package server

import (
	"context"
	"github.com/apubd24/racetalk/backend/internal/notify"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apubd24/racetalk/backend/internal/account"
	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/airuntime"
	"github.com/apubd24/racetalk/backend/internal/analytics"
	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/auth"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/callcontrol"
	"github.com/apubd24/racetalk/backend/internal/captcha"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/cluster"
	"github.com/apubd24/racetalk/backend/internal/connect"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/kam"
	"github.com/apubd24/racetalk/backend/internal/payments"
	"github.com/apubd24/racetalk/backend/internal/pbx"
	"github.com/apubd24/racetalk/backend/internal/provisioning"
	"github.com/apubd24/racetalk/backend/internal/push"
	"github.com/apubd24/racetalk/backend/internal/security"
	"github.com/apubd24/racetalk/backend/internal/signup"
	"github.com/apubd24/racetalk/backend/internal/storage"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

type Server struct {
	D           *app.Deps
	Handler     http.Handler
	Payments    *payments.Service
	Provisioner *provisioning.Provisioner
	Dialer      *voiceblast.Dialer
	Relay       *events.Relay
	Connect     *connect.Handler
	Cluster     *cluster.Service
	Storage     *storage.Service
	Analytics   *analytics.Service
	Captcha     *captcha.Service
	Push        *push.Service
}

func New(d *app.Deps) *Server {
	s := &Server{D: d}
	mux := http.NewServeMux()
	authSvc := &auth.Service{D: d}
	wrap := func(h http.HandlerFunc) http.Handler { return httpx.Auth(authSvc)(h) }
	admin := func(h http.HandlerFunc) http.Handler {
		return httpx.Auth(authSvc, "super_admin", "platform_support")(h)
	}

	// media-layer drivers: the media node pool (Global Admin > Call distribution) picks the
	// Asterisk node; before any node is registered, the single ARI from the environment is used,
	// and without that, log drivers (no real calls).
	token := os.Getenv("RT_INTERNAL_TOKEN")
	s.Cluster = cluster.NewService(d, splitList(os.Getenv("RT_KAMAILIO_RPC_URLS")))
	var fbOrig voiceblast.Originator = voiceblast.LogOriginator{}
	var fbClick connect.ClickDialer = connect.LogClickDialer{}
	if d.Cfg.ARIURL != "" {
		ari := &callcontrol.ARI{BaseURL: d.Cfg.ARIURL, User: d.Cfg.ARIUser, Pass: d.Cfg.ARIPass, Trunk: "carrier", DB: d.DB}
		fbOrig, fbClick = ari, ari
	}
	pool := &cluster.Originator{S: s.Cluster, Trunk: "carrier", Fallback: fbOrig, FallbackClick: fbClick}
	var orig voiceblast.Originator = pool
	var click connect.ClickDialer = pool
	s.Storage = storage.New(d)
	s.Analytics = &analytics.Service{D: d}
	var brain ai.Brain
	if os.Getenv("AI_LLM_PROVIDER") == "anthropic" {
		brain = ai.NewClaudeBrainFromEnv()
	}

	s.Payments = payments.NewService(d)
	s.Provisioner = provisioning.New(d)
	s.Dialer = &voiceblast.Dialer{D: d, Orig: orig}
	s.Connect = &connect.Handler{D: d, Click: click, Orig: orig}
	s.Payments.OnSuccess("signup", signup.OnPaid)
	billing.RegisterPaymentHandlers(s.Payments, d.Cfg.VATPercent)
	s.Relay = &events.Relay{DB: d.DB, Subs: []events.Subscriber{s.Connect.Subscriber}}

	(&catalogue.Handler{D: d}).Routes(mux)
	s.Payments.Routes(mux)
	s.Captcha = &captcha.Service{DB: d.DB, Sealer: d.Sealer, Key: security.DeriveKey(d.Cfg.JWTSigningKey, "captcha"), Env: d.Cfg.Env}
	s.Captcha.Routes(mux, admin)
	s.Push = &push.Service{DB: d.DB, Sealer: d.Sealer}
	(&push.Handler{S: s.Push, Token: token}).Routes(mux, admin)
	(&signup.Handler{D: d, Payments: s.Payments, Captcha: s.Captcha, Kick: s.Provisioner.Kick}).Routes(mux)
	authSvc.Routes(mux, wrap)
	(&pbx.Handler{D: d}).Routes(mux, wrap)
	(&voiceblast.Handler{D: d, Dialer: s.Dialer}).Routes(mux, wrap)
	(&ai.Handler{D: d, Brain: brain}).Routes(mux, wrap)
	(&billing.Handler{D: d, Payments: s.Payments}).Routes(mux, wrap)
	s.Connect.Routes(mux, wrap)
	(&account.Handler{D: d, Kick: s.Provisioner.Kick}).Routes(mux, wrap, admin)
	(&callcontrol.Handler{D: d, Token: token, Brain: brain}).Routes(mux)
	(&cluster.Handler{S: s.Cluster, Token: token}).Routes(mux, admin)
	(&storage.Handler{S: s.Storage, Token: token}).Routes(mux, wrap, admin)
	(&analytics.Handler{S: s.Analytics}).Routes(mux, admin)
	(&airuntime.AdminHandler{D: d}).Routes(mux, wrap, admin)
	(&kam.Handler{D: d}).Routes(mux, admin)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := d.DB.Ping(ctx); err != nil {
			http.Error(w, "db not ready", 503)
			return
		}
		w.Write([]byte("ready"))
	})

	// Local/single-node convenience: serve the static website at / and the portal at /portal/.
	// In production nginx serves these from the www/app hosts.
	// Local-only dev inbox: shows OTPs and email links the log driver captured, so the
	// signup can be tried without an SMS gateway. Never registered outside RT_ENV=local.
	if d.Cfg.Env == "local" {
		if c, ok := d.Notify.(notify.Composite); ok {
			if mem, ok := c.SMSDriver.(*notify.Memory); ok {
				mux.HandleFunc("GET /dev/v1/inbox", func(w http.ResponseWriter, r *http.Request) {
					httpx.JSON(w, 200, map[string]any{"messages": mem.Recent(20)})
				})
			}
		}
	}

	if d.Cfg.Env != "production" {
		if st, err := os.Stat(d.Cfg.PortalDir); err == nil && st.IsDir() {
			mux.Handle("GET /portal/", spa("/portal/", d.Cfg.PortalDir))
		}
		if st, err := os.Stat(d.Cfg.WebsiteDir); err == nil && st.IsDir() {
			mux.Handle("GET /", http.FileServer(http.Dir(d.Cfg.WebsiteDir)))
		}
	}

	var h http.Handler = mux
	h = httpx.CORS(d.Cfg.CORSOrigins, h)
	h = httpx.SecurityHeaders(h)
	h = httpx.Logging(h)
	s.Handler = h
	return s
}

func spa(prefix, dir string) http.Handler {
	fs := http.StripPrefix(prefix, http.FileServer(http.Dir(dir)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, prefix)
		if p != "" {
			if _, err := os.Stat(filepath.Join(dir, filepath.Clean("/"+p))); err != nil {
				http.ServeFile(w, r, filepath.Join(dir, "index.html"))
				return
			}
		}
		fs.ServeHTTP(w, r)
	})
}

// RunWorkers starts background loops: provisioning, dialer, outbox relay, webhooks, renewals, expiry.
func (s *Server) RunWorkers(ctx context.Context) {
	go s.Provisioner.Run(ctx)
	go s.Dialer.Run(ctx)
	go s.Relay.Run(ctx)
	go every(ctx, 15*time.Second, "webhooks", func(ctx context.Context) error { return s.Connect.RetryDeliveries(ctx) })
	go every(ctx, 5*time.Minute, "renewals", func(ctx context.Context) error {
		_, err := billing.RenewDue(ctx, s.D.DB, s.D.Cfg.VATPercent, time.Now())
		return err
	})
	go every(ctx, 1*time.Hour, "overdue", func(ctx context.Context) error {
		_, err := billing.SuspendOverdue(ctx, s.D.DB, 7)
		return err
	})
	go s.Cluster.Run(ctx)
	go s.Analytics.Run(ctx)
	go every(ctx, 1*time.Hour, "captcha-push-prune", func(ctx context.Context) error {
		s.Captcha.Prune(ctx)
		s.Push.Prune(ctx)
		return nil
	})
	go every(ctx, 1*time.Minute, "signup-expiry", func(ctx context.Context) error { return signup.ExpireStale(ctx, s.D.DB) })
}

func every(ctx context.Context, d time.Duration, name string, fn func(context.Context) error) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		if err := fn(ctx); err != nil {
			slog.Error("worker", "name", name, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
