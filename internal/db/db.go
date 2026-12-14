package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const (
	migrationLockKey       = "tasks_expressive_migrations"
	defaultJanitorInterval = 1 * time.Hour
	softDeleteRetention    = 7 * 24 * time.Hour
)

// OpenPool configures a pgxpool.Pool tuned for low idle CPU/RAM on single-node or K3s deployments.
func OpenPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}

	poolCfg.MaxConns = 10
	poolCfg.MinConns = 0
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	poolCfg.HealthCheckPeriod = 1 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return pool, nil
}

// Migrate runs embedded goose SQL migrations under a PostgreSQL session advisory lock
// so concurrent replicas starting during rolling updates never race on DDL.
func Migrate(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration lock connection: %w", err)
	}
	defer lockConn.Release()

	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", migrationLockKey); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, unlockErr := lockConn.Exec(unlockCtx, "SELECT pg_advisory_unlock(hashtext($1))", migrationLockKey); unlockErr != nil && logger != nil {
			logger.Warn("failed to release migration advisory lock", "error", unlockErr)
		}
	}()

	subFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("open embedded migrations dir: %w", err)
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, subFS)
	if err != nil {
		return fmt.Errorf("init goose provider: %w", err)
	}

	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}

	if logger != nil {
		logger.Info("database migrations complete", "applied", len(results))
	}
	return nil
}

// StartJanitor launches a background goroutine that periodically purges expired
// sessions and soft-deleted tasks older than 7 days. Stops cleanly when ctx is canceled.
func StartJanitor(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, interval time.Duration) {
	if interval <= 0 {
		interval = defaultJanitorInterval
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCleanupOnce(ctx, pool, logger)
			}
		}
	}()
}

func runCleanupOnce(parentCtx context.Context, pool *pgxpool.Pool, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()

	sessTag, err := pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`)
	if err != nil {
		if logger != nil && parentCtx.Err() == nil {
			logger.Warn("janitor failed to purge expired sessions", "error", err)
		}
	}

	cutoff := time.Now().UTC().Add(-softDeleteRetention)
	taskTag, taskErr := pool.Exec(ctx, `DELETE FROM tasks WHERE deleted_at IS NOT NULL AND deleted_at < $1`, cutoff)
	if taskErr != nil {
		if logger != nil && parentCtx.Err() == nil {
			logger.Warn("janitor failed to purge soft-deleted tasks", "error", taskErr)
		}
	}

	if logger != nil && err == nil && taskErr == nil {
		if sessTag.RowsAffected() > 0 || taskTag.RowsAffected() > 0 {
			logger.Info("janitor purge complete",
				"expired_sessions", sessTag.RowsAffected(),
				"purged_tasks", taskTag.RowsAffected(),
			)
		}
	}
}
