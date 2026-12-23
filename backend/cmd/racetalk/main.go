// Command racetalk is the raceTalk control plane.
//
//	racetalk migrate     apply database migrations
//	racetalk seed        load catalogue, rate plans, starter kits (and sample numbers outside production)
//	racetalk api         run the HTTP API and background workers (default)
//	racetalk ai-runtime  AI Voice Agent Runtime (STT, LLM + RAG, TTS, tools, sessions)
//	racetalk ai-gateway  AI Media Gateway (AudioSocket from Asterisk, VAD, barge-in); no database
//	racetalk media-sync  on each Asterisk node: move recordings and voicemail to the assigned bucket
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/apubd24/racetalk/backend/internal/airuntime"
	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/auth"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/config"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/mediagw"
	"github.com/apubd24/racetalk/backend/internal/mediasync"
	"github.com/apubd24/racetalk/backend/internal/notify"
	"github.com/apubd24/racetalk/backend/internal/security"
	"github.com/apubd24/racetalk/backend/internal/server"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cmd := "api"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// services that only talk HTTP to the platform: no database, no app secrets
	switch cmd {
	case "ai-gateway":
		return runGateway(ctx)
	case "media-sync":
		return runMediaSync(ctx)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer pool.Close()
	sealer, err := security.NewSealer(cfg.EncKey)
	if err != nil {
		return err
	}
	d := &app.Deps{DB: pool, Cfg: cfg, Sealer: sealer, Notify: notifier(cfg)}

	switch cmd {
	case "migrate":
		applied, err := db.Migrate(ctx, pool)
		if err != nil {
			return err
		}
		slog.Info("migrations applied", "files", applied)
		return nil
	case "seed":
		if _, err := db.Migrate(ctx, pool); err != nil {
			return err
		}
		if err := catalogue.Seed(ctx, d); err != nil {
			return err
		}
		tok, err := auth.EnsureSuperAdmin(ctx, pool, os.Getenv("RT_ADMIN_EMAIL"), os.Getenv("RT_ADMIN_PASSWORD"))
		if err != nil {
			return err
		}
		if tok != "" {
			fmt.Printf("Super admin created. Set the password within 24h: %s/set-password?token=%s\n", cfg.PublicBaseURL, tok)
		}
		slog.Info("seed complete")
		return nil
	case "api":
		if cfg.Env != "production" {
			if _, err := db.Migrate(ctx, pool); err != nil {
				return err
			}
		}
		s := server.New(d)
		s.RunWorkers(ctx)
		srv := &http.Server{Addr: cfg.HTTPAddr, Handler: s.Handler, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			sh, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			srv.Shutdown(sh)
		}()
		slog.Info("raceTalk API listening", "addr", cfg.HTTPAddr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case "ai-runtime":
		rt := airuntime.New(pool, sealer, os.Getenv("RT_INTERNAL_TOKEN"))
		if rt.Token == "" {
			return errors.New("RT_INTERNAL_TOKEN is required")
		}
		go func() {
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if err := rt.SweepIdle(ctx); err != nil {
						slog.Error("ai session sweep", "err", err)
					}
				}
			}
		}()
		return serveHTTP(ctx, envOr("RT_AI_RUNTIME_ADDR", ":8090"), rt.Handler(), "AI Voice Agent Runtime")
	}
	return fmt.Errorf("unknown command %q (migrate | seed | api | ai-runtime | ai-gateway | media-sync)", cmd)
}

func notifier(cfg *config.Config) notify.Notifier {
	mem := &notify.Memory{}
	c := notify.Composite{SMSDriver: mem, EmailDriver: mem}
	if cfg.SMSDriver == "http" && cfg.SMSHTTPURL != "" {
		c.SMSDriver = notify.HTTPSMS{URL: cfg.SMSHTTPURL}
	}
	if cfg.EmailDriver == "smtp" && cfg.SMTPAddr != "" {
		c.EmailDriver = notify.SMTPEmail{Addr: cfg.SMTPAddr, From: cfg.SMTPFrom}
	}
	return c
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func serveHTTP(ctx context.Context, addr string, h http.Handler, name string) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	slog.Info(name+" listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// runGateway: AudioSocket on RT_AI_GATEWAY_ADDR (:9092), health/metrics on RT_AI_GATEWAY_HTTP (:9093).
func runGateway(ctx context.Context) error {
	tok := os.Getenv("RT_INTERNAL_TOKEN")
	urls := strings.Split(envOr("RT_AI_RUNTIME_URLS", "http://127.0.0.1:8090"), ",")
	if tok == "" {
		return errors.New("RT_INTERNAL_TOKEN is required")
	}
	host, _ := os.Hostname()
	max, _ := strconv.Atoi(envOr("RT_AI_GATEWAY_MAX_SESSIONS", "200"))
	g := &mediagw.Gateway{Name: envOr("RT_AI_GATEWAY_NAME", host), Runtime: &mediagw.HTTPRuntime{URLs: urls, Token: tok},
		VAD: mediagw.DefaultVAD(), MaxSessions: max}
	ln, err := net.Listen("tcp", envOr("RT_AI_GATEWAY_ADDR", ":9092"))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(g.MetricsText())) })
	go serveHTTP(ctx, envOr("RT_AI_GATEWAY_HTTP", ":9093"), mux, "AI Media Gateway health")
	slog.Info("AI Media Gateway listening (AudioSocket)", "addr", ln.Addr().String(), "runtime", urls)
	return g.Serve(ctx, ln)
}

func runMediaSync(ctx context.Context) error {
	s := &mediasync.Syncer{API: envOr("RT_API_URL", "http://127.0.0.1:8080"), Token: os.Getenv("RT_INTERNAL_TOKEN"),
		RecDir: envOr("RT_REC_DIR", "/var/spool/asterisk/racetalk/recordings"), VMDir: envOr("RT_VM_DIR", "/var/spool/asterisk/voicemail"),
		DeleteVoicemail: os.Getenv("RT_MEDIA_SYNC_DELETE_VM") == "true", MinAge: 10 * time.Second}
	if s.Token == "" {
		return errors.New("RT_INTERNAL_TOKEN is required")
	}
	slog.Info("media-sync started", "recordings", s.RecDir, "voicemail", s.VMDir)
	s.Run(ctx)
	return nil
}
