// Command server runs the uptime monitor: it loads sites from the database,
// starts a monitoring goroutine for each, and serves the API and dashboard.
//
// Configuration comes from environment variables:
//
//	PORT       port to listen on            (default 8080)
//	DB_PATH    SQLite database file          (default uptime.db)
//	RETENTION     how long to keep check results (default 168h, i.e. 7 days)
//	ALLOW_SIGNUP  let anyone create an account   (default true)
//	TRUST_PROXY   trust X-Forwarded-* headers     (default false; true behind Fly.io etc.)
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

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

	manager := monitor.NewManager(ctx, monitor.NewChecker(10*time.Second), db, logger)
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
		Handler: api.New(db, manager, logger, web.Static(), api.Options{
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
	// then wait for monitoring goroutines to exit.
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	manager.Wait()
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
