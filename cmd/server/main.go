package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/damacus/tasks-expressive/internal/auth"
	"github.com/damacus/tasks-expressive/internal/config"
	"github.com/damacus/tasks-expressive/internal/db"
	"github.com/damacus/tasks-expressive/internal/googlesync"
	"github.com/damacus/tasks-expressive/internal/httpapi"
	"github.com/damacus/tasks-expressive/internal/store"
	"github.com/damacus/tasks-expressive/web"
)

func main() {
	migrateOnly := flag.Bool("migrate-only", false, "run embedded database migrations and exit")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if *migrateOnly || cfg.AutoMigrate {
		if err := db.Migrate(ctx, pool, logger); err != nil {
			logger.Error("database migration failed", "error", err)
			os.Exit(1)
		}
	}
	if *migrateOnly {
		logger.Info("migrate-only completed successfully")
		return
	}

	db.StartJanitor(ctx, pool, logger, time.Hour)

	pgStore := store.NewPostgresStore(pool)
	authSvc := auth.NewService(cfg, pgStore, logger, nil)
	authSvc.WarmDiscovery(ctx)

	googleSyncSvc := googlesync.NewService(cfg, pgStore, logger, googlesync.Options{})
	if googleSyncSvc.Enabled() {
		googleSyncSvc.Start(ctx)
		defer googleSyncSvc.Stop()
	}

	apiSrv := httpapi.NewServer(pgStore, authSvc, web.Assets, logger, httpapi.WithGoogleSync(googleSyncSvc))

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiSrv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting HTTP server",
			"addr", cfg.ListenAddr,
			"dev_auth_bypass", cfg.DevAuthBypass,
			"cookie_secure", cfg.CookieSecure,
			"google_sync_enabled", googleSyncSvc.Enabled(),
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received; draining connections")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
			os.Exit(1)
		}
	case err := <-errCh:
		if err != nil {
			logger.Error("HTTP server failed", "error", err)
			os.Exit(1)
		}
	}
	logger.Info("server stopped")
}
