package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresClient is the narrow interface gateway code uses to talk to PG.
// Backed by pgxpool.Pool in production; tests can inject a fake. The
// transactional surface mirrors pgxpool/pgx so the worker can do
// SELECT ... FOR UPDATE SKIP LOCKED + UPDATE in one tx.
type PostgresClient interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
	Ping(ctx context.Context) error
	Close()
}

// ErrPostgresDisabled is returned by NewPostgresClient when no DSN is
// configured. Callers (outbox writer/worker) treat this as "L2 not
// available" and downgrade gracefully — Kafka stays the only delivery
// tier, and dropped writes are logged with WARN.
var ErrPostgresDisabled = errors.New("postgres dsn not configured")

// NewPostgresClient builds a pgxpool.Pool from PostgresConfig. Returns
// ErrPostgresDisabled when DSN is empty so the caller can decide whether
// to fail-closed (production) or skip (dev/test).
func NewPostgresClient(ctx context.Context, cfg PostgresConfig) (PostgresClient, error) {
	if cfg.DSN == "" {
		return nil, ErrPostgresDisabled
	}
	cfg.ApplyDefaults()

	pcfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("parse pg dsn: %w", err)
	}
	pcfg.MaxConns = int32(cfg.MaxConns)
	pcfg.MinConns = int32(cfg.MinConns)
	pcfg.MaxConnIdleTime = time.Duration(cfg.MaxConnIdleSec) * time.Second
	pcfg.MaxConnLifetime = time.Duration(cfg.MaxConnLifetimeSec) * time.Second
	pcfg.HealthCheckPeriod = time.Duration(cfg.HealthCheckIntervalMs) * time.Millisecond
	pcfg.ConnConfig.ConnectTimeout = time.Duration(cfg.ConnectTimeoutMs) * time.Millisecond

	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return nil, fmt.Errorf("init pg pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.ConnectTimeoutMs)*time.Millisecond)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg: %w", err)
	}
	return pool, nil
}
