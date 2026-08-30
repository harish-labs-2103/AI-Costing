//go:build integration

// Package integration exercises the MVP path end to end against real
// ClickHouse and Postgres containers.
//
// The unit suites prove each package is right in isolation. These prove the
// seams: that the column list matches the schema, that the rate card loaded
// from Postgres prices a span the way the fixtures say it should, and that a
// span posted over OTLP comes back out of an aggregate query with the same
// number of dollars attached.
package integration

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	chmodule "github.com/testcontainers/testcontainers-go/modules/clickhouse"
	pgmodule "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/clickhouse"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
	"github.com/harish-labs-2103/AI-Costing/migrations"
)

const (
	tenantID  = "acme"
	ingestKey = "test-ingest-key"
	queryKey  = "test-query-key"

	chDatabase = "aicost"
	chUsername = "default"
	// A real password, not an empty one. With CLICKHOUSE_PASSWORD="" the
	// entrypoint's user setup races the HTTP port becoming reachable, and a
	// connection that lands in between is rejected with "authentication
	// failed" — intermittently, which is worse than always.
	chPassword = "clickhouse"
)

type stack struct {
	pg  *postgres.Client
	ch  *clickhouse.Client
	log *slog.Logger
}

// newStack brings up both stores, migrates them, and seeds the test tenant.
//
// One container pair per test, not one shared across the package: a shared
// database makes tests order-dependent, and an order-dependent integration
// suite is one that gets marked flaky and then ignored.
func newStack(t *testing.T) *stack {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	pgContainer, err := pgmodule.Run(ctx, "postgres:16-alpine",
		pgmodule.WithDatabase("aicost"),
		pgmodule.WithUsername("aicost"),
		pgmodule.WithPassword("aicost"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = pgContainer.Terminate(context.Background()) })

	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres dsn: %v", err)
	}

	pg, err := postgres.New(ctx, config.Postgres{
		DSN: dsn, MaxConns: 4, DialTimeout: config.Duration(10 * time.Second),
	}, log)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pg.Close)

	if _, err := postgres.Migrate(ctx, pg, migrations.Up); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	if err := postgres.SeedDevTenant(ctx, pg, "test", tenantID, ingestKey, queryKey); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	chContainer, err := chmodule.Run(ctx, "clickhouse/clickhouse-server:24.8-alpine",
		chmodule.WithDatabase(chDatabase),
		chmodule.WithUsername(chUsername),
		chmodule.WithPassword(chPassword),
		// The module waits on the HTTP port; we connect on the native one.
		testcontainers.WithWaitStrategy(wait.ForAll(
			wait.ForHTTP("/").WithPort("8123/tcp"),
			wait.ForListeningPort("9000/tcp"),
		).WithStartupTimeoutDefault(90*time.Second)),
	)
	if err != nil {
		t.Fatalf("start clickhouse: %v", err)
	}
	t.Cleanup(func() { _ = chContainer.Terminate(context.Background()) })

	host, err := chContainer.ConnectionHost(ctx)
	if err != nil {
		t.Fatalf("clickhouse host: %v", err)
	}

	ch, err := clickhouse.New(ctx, config.ClickHouse{
		Addrs: []string{host}, Database: chDatabase,
		Username: chUsername, Password: chPassword,
		DialTimeout: config.Duration(10 * time.Second), MaxOpenConns: 4,
	}, log, nil)
	if err != nil {
		t.Fatalf("connect clickhouse: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })

	if _, err := clickhouse.Migrate(ctx, ch, migrations.Up); err != nil {
		t.Fatalf("migrate clickhouse: %v", err)
	}

	return &stack{pg: pg, ch: ch, log: log}
}
