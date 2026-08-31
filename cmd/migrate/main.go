// Command migrate applies the ClickHouse and Postgres schema.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/clickhouse"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
	"github.com/harish-labs-2103/AI-Costing/migrations"
)

func main() {
	var (
		configPath = flag.String("config", os.Getenv("AICOST_CONFIG"), "path to a config file")
		target     = flag.String("target", "all", "all | postgres | clickhouse")
		direction  = flag.String("direction", "up", "up | down (down applies one step)")
		confirm    = flag.Bool("confirm", false, "required for -direction down")
		seed       = flag.Bool("seed-dev-tenant", false, "create the local development tenant and keys")
	)
	flag.Parse()

	if err := run(*configPath, *target, *direction, *confirm, *seed); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		os.Exit(1)
	}
}

func run(configPath, target, direction string, confirm, seed bool) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	log := observability.NewLogger(cfg.Log, "migrate", cfg.Env)

	dir := migrations.Direction(direction)
	if dir != migrations.Up && dir != migrations.Down {
		return fmt.Errorf("unknown direction %q", direction)
	}
	if dir == migrations.Down && !confirm {
		return fmt.Errorf("-direction down drops schema; pass -confirm to proceed")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if target == "all" || target == "postgres" {
		pg, err := postgres.New(ctx, cfg.Postgres, log)
		if err != nil {
			return err
		}
		defer pg.Close()

		applied, err := postgres.Migrate(ctx, pg, dir)
		if err != nil {
			return err
		}
		log.Info("postgres migrations complete", "applied", applied)

		if seed {
			// os.Getenv, not cfg.Env. This is an interlock asking "did an
			// operator deliberately declare this a development host", and
			// config defaulting answers that question with "development" when
			// nobody answered it at all.
			if err := postgres.SeedDevTenant(ctx, pg, os.Getenv("AICOST_ENV"), "acme",
				envOr("AICOST_DEV_INGEST_KEY", "dev-ingest-key"),
				envOr("AICOST_DEV_QUERY_KEY", "dev-query-key")); err != nil {
				return err
			}
		}
	}

	if target == "all" || target == "clickhouse" {
		ch, err := clickhouse.New(ctx, cfg.ClickHouse, log, nil)
		if err != nil {
			return err
		}
		defer func() { _ = ch.Close() }()

		applied, err := clickhouse.Migrate(ctx, ch, dir)
		if err != nil {
			return err
		}
		log.Info("clickhouse migrations complete", "applied", applied)
	}

	return nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
