// Command server runs the uptime monitor: it loads sites from the database,
// starts a monitoring goroutine for each, and serves the API and dashboard.
//
// Configuration comes from environment variables:
//
//	PORT          port to listen on               (default 8080)
//	DB_PATH       SQLite database file            (default uptime.db)
//	RETENTION     how long to keep check results  (default 168h, i.e. 7 days)
//	ALLOW_SIGNUP  let anyone create an account    (default true)
//	TRUST_PROXY   trust X-Forwarded-* headers     (default false; true behind Fly.io etc.)
//	BLOCK_PRIVATE_IPS  refuse to check private/internal addresses (default false;
//	              set true on any public server)
//	DEMO_SITES    add well-known sites to the public homepage on first run (default true)
//
// Email alerts are turned on by setting SMTP_HOST, plus SMTP_PORT (default
// 587), SMTP_USERNAME, SMTP_PASSWORD and SMTP_FROM.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ArhamC/uptime-monitor/internal/alert"
	"github.com/ArhamC/uptime-monitor/internal/api"
	"github.com/ArhamC/uptime-monitor/internal/monitor"
	"github.com/ArhamC/uptime-monitor/internal/store"
	"github.com/ArhamC/uptime-monitor/web"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	port := getenv("PORT", "8080")
	dbPath := getenv("DB_PATH", "uptime.db")
	retention, err := time.ParseDuration(getenv("RETENTION", "168h"))
	if err != nil {
		return errors.New("RETENTION must be a duration like 168h")
	}

	// ctx is cancelled when you press Ctrl+C (or Docker sends SIGTERM),
	// which tells every goroutine to finish up.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	smtpPort, err := strconv.Atoi(getenv("SMTP_PORT", "587"))
	if err != nil {
		return errors.New("SMTP_PORT must be a number")
	}
	mailer, err := alert.NewMailer(alert.SMTPConfig{
		Host:     os.Getenv("SMTP_HOST"),
		Port:     smtpPort,
		Username: os.Getenv("SMTP_USERNAME"),
		Password: os.Getenv("SMTP_PASSWORD"),
		From:     os.Getenv("SMTP_FROM"),
	})
	if err != nil {
		return err
	}
	logger.Info("alerts ready", "discord", true, "email", mailer != nil)
	alerts := alert.NewDispatcher(db, alert.NewDiscord(), mailer, logger)

	publicOnly := getenv("BLOCK_PRIVATE_IPS", "false") == "true"
	checker := monitor.NewChecker(10*time.Second, publicOnly)
	manager := monitor.NewManager(ctx, checker, db, alerts, logger)
	if getenv("DEMO_SITES", "true") == "true" {
		added, err := db.SeedDemoSites(ctx)
		if err != nil {
			return err
		}
		if len(added) > 0 {
			logger.Info("added demo sites to the public homepage", "count", len(added))
		}
	}

	sites, err := db.ListAllSites(ctx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		manager.Start(site)
	}
	logger.Info("monitoring started", "sites", len(sites))

	go pruneLoop(ctx, db, retention, logger)

	srv := &http.Server{
		Addr: ":" + port,
		Handler: api.New(api.Deps{
			Store:     db,
			Scheduler: manager,
			Alerts:    alerts,
			Checker:   checker,
			Logger:    logger,
			Static:    web.Static(),
		}, api.Options{
			AllowSignup: getenv("ALLOW_SIGNUP", "true") == "true",
			TrustProxy:  getenv("TRUST_PROXY", "false") == "true",
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Serve in the background so this goroutine can wait for Ctrl+C.
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("dashboard ready", "url", "http://localhost:"+port)
		serverErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
	}

	// Graceful shutdown: stop accepting requests, let in-flight ones finish,
	// then wait for monitoring goroutines and any alerts still being sent.
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	manager.Wait()
	alerts.Wait()
	return nil
}

// pruneLoop deletes old check results once an hour.
func pruneLoop(ctx context.Context, db *store.Store, retention time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if n, err := db.PruneBefore(ctx, time.Now().Add(-retention)); err != nil {
			logger.Error("prune failed", "err", err)
		} else if n > 0 {
			logger.Info("pruned old checks", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
