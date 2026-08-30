// Package clickhouse is the analytical store: the write path for enriched
// spans and the read path for aggregates.
//
// Hand-written SQL throughout. An ORM over ClickHouse hides the query plan,
// and on an analytical store the plan is the product — whether a dashboard
// reads a hundred rollup rows or scans a billion spans is not an
// implementation detail the customer can be shielded from.
package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
)

// Client owns the connection pool.
type Client struct {
	conn    driver.Conn
	db      string
	log     *slog.Logger
	metrics *observability.Metrics
}

// New dials ClickHouse and verifies the connection before returning.
//
// Verifying at construction is the difference between a deploy that fails
// immediately and one that succeeds, serves traffic, and drops every span
// until someone notices the write errors.
func New(ctx context.Context, cfg config.ClickHouse, log *slog.Logger, m *observability.Metrics) (*Client, error) {
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: cfg.Addrs,
		Auth: clickhouse.Auth{
			Database: cfg.Database,
			Username: cfg.Username,
			Password: cfg.Password,
		},
		DialTimeout:  cfg.DialTimeout.D(),
		MaxOpenConns: cfg.MaxOpenConns,
		MaxIdleConns: cfg.MaxOpenConns / 2,
		// LZ4 over the wire. Span batches are highly repetitive — the same
		// model, tenant and attribute keys thousands of times — so this is
		// most of the network cost for almost none of the CPU.
		Compression: &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
		Settings: clickhouse.Settings{
			// Reject a query that would read the whole table rather than
			// letting one dashboard tab saturate the cluster.
			"max_execution_time": 30,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("clickhouse: open: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout.D())
	defer cancel()
	if err := conn.Ping(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clickhouse: ping %v: %w", cfg.Addrs, err)
	}

	if log == nil {
		log = slog.Default()
	}
	return &Client{conn: conn, db: cfg.Database, log: log, metrics: m}, nil
}

// Conn exposes the driver connection for migrations and integration tests.
func (c *Client) Conn() driver.Conn { return c.conn }

// Ping is the health check.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c.conn.Ping(ctx); err != nil {
		return fmt.Errorf("clickhouse: ping: %w", err)
	}
	return nil
}

// Close releases the pool.
func (c *Client) Close() error { return c.conn.Close() }
