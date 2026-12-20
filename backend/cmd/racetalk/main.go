// Command racetalk is the raceTalk control plane.
//
//	racetalk migrate     apply database migrations
//	racetalk seed        load catalogue, rate plans, starter kits (and sample numbers outside production)
//	racetalk api         run the HTTP API and background workers (default)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/auth"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/config"
	"github.com/apubd24/racetalk/backend/internal/db"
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
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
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
	}
	return fmt.Errorf("unknown command %q (migrate | seed | api)", cmd)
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
