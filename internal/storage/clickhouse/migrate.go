package clickhouse

import (
	"context"
	"fmt"

	"github.com/harish-labs-2103/AI-Costing/migrations"
)

const createSchemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    UInt32,
	name       String,
	applied_at DateTime DEFAULT now()
)
ENGINE = MergeTree
ORDER BY version`

// Migrate applies pending migrations in order.
//
// ClickHouse has no transactional DDL, so unlike Postgres a failure part-way
// through a multi-statement migration leaves the earlier statements applied.
// Every statement in migrations/clickhouse is therefore written to be
// idempotent — IF NOT EXISTS, IF EXISTS — so that re-running the failed
// migration after a fix converges rather than erroring on the half that
// already succeeded.
func Migrate(ctx context.Context, c *Client, dir migrations.Direction) ([]int, error) {
	if err := c.conn.Exec(ctx, createSchemaMigrations); err != nil {
		return nil, fmt.Errorf("clickhouse: create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, c)
	if err != nil {
		return nil, err
	}

	steps, err := migrations.Load(migrations.ClickHouse, dir)
	if err != nil {
		return nil, err
	}

	var ran []int
	for _, m := range steps {
		wanted := dir == migrations.Up && !applied[m.Version]
		if dir == migrations.Down {
			wanted = applied[m.Version]
		}
		if !wanted {
			continue
		}

		for i, stmt := range m.Statements {
			if err := c.conn.Exec(ctx, stmt); err != nil {
				return ran, fmt.Errorf("clickhouse: migration %s statement %d: %w", m.File, i+1, err)
			}
		}

		if dir == migrations.Up {
			err = c.conn.Exec(ctx,
				`INSERT INTO schema_migrations (version, name) VALUES (?, ?)`, uint32(m.Version), m.Name)
		} else {
			err = c.conn.Exec(ctx,
				`ALTER TABLE schema_migrations DELETE WHERE version = ?`, uint32(m.Version))
		}
		if err != nil {
			return ran, fmt.Errorf("clickhouse: record migration %d: %w", m.Version, err)
		}

		ran = append(ran, m.Version)
		c.log.Info("migration applied", "store", "clickhouse",
			"direction", string(dir), "version", m.Version, "name", m.Name)

		if dir == migrations.Down {
			break
		}
	}
	return ran, nil
}

func appliedVersions(ctx context.Context, c *Client) (map[int]bool, error) {
	rows, err := c.conn.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: read schema_migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	applied := map[int]bool{}
	for rows.Next() {
		var v uint32
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("clickhouse: scan schema_migrations: %w", err)
		}
		applied[int(v)] = true
	}
	return applied, rows.Err()
}
