// Package postgres is the control-plane store: tenants, API keys and the rate
// card. Small, transactional data — everything analytical lives in ClickHouse.
package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
)

// Client owns the connection pool.
type Client struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// New dials Postgres and verifies the connection before returning.
func New(ctx context.Context, cfg config.Postgres, log *slog.Logger) (*Client, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}
	poolCfg.MaxConns = cfg.MaxConns
	poolCfg.ConnConfig.ConnectTimeout = cfg.DialTimeout.D()
	// A connection that has been idle for half an hour is usually one a
	// firewall has already silently dropped; recycling beats discovering it
	// mid-query.
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	poolCfg.MaxConnLifetime = time.Hour

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout.D())
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}

	if log == nil {
		log = slog.Default()
	}
	return &Client{pool: pool, log: log}, nil
}

// Pool exposes the pool for migrations and integration tests.
func (c *Client) Pool() *pgxpool.Pool { return c.pool }

// Ping is the health check.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c.pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: ping: %w", err)
	}
	return nil
}

// Close releases the pool.
func (c *Client) Close() { c.pool.Close() }
