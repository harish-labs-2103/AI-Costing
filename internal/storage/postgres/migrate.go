package postgres

import (
	"context"
	"fmt"

	"github.com/harish-labs-2103/AI-Costing/migrations"
)

const createSchemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version     integer PRIMARY KEY,
	name        text        NOT NULL,
	applied_at  timestamptz NOT NULL DEFAULT now()
)`

// Migrate applies pending migrations in order.
//
// Each migration runs inside one transaction together with the row recording
// it. Postgres has transactional DDL, so a migration that fails halfway leaves
// no partial schema and no bookkeeping row claiming it succeeded — the two
// failure modes that turn a bad migration into a manual repair job.
func Migrate(ctx context.Context, c *Client, dir migrations.Direction) ([]int, error) {
	if _, err := c.pool.Exec(ctx, createSchemaMigrations); err != nil {
		return nil, fmt.Errorf("postgres: create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, c)
	if err != nil {
		return nil, err
	}

	steps, err := migrations.Load(migrations.Postgres, dir)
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

		if err := runStep(ctx, c, m, dir); err != nil {
			return ran, err
		}
		ran = append(ran, m.Version)
		c.log.Info("migration applied", "store", "postgres",
			"direction", string(dir), "version", m.Version, "name", m.Name)

		if dir == migrations.Down {
			// One step at a time. Rolling back the whole history because a
			// flag was mistyped is not a recoverable accident.
			break
		}
	}
	return ran, nil
}

func runStep(ctx context.Context, c *Client, m migrations.Migration, dir migrations.Direction) error {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin migration %d: %w", m.Version, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for i, stmt := range m.Statements {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("postgres: migration %s statement %d: %w", m.File, i+1, err)
		}
	}

	if dir == migrations.Up {
		_, err = tx.Exec(ctx,
			`INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`, m.Version, m.Name)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, m.Version)
	}
	if err != nil {
		return fmt.Errorf("postgres: record migration %d: %w", m.Version, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit migration %d: %w", m.Version, err)
	}
	return nil
}

func appliedVersions(ctx context.Context, c *Client) (map[int]bool, error) {
	rows, err := c.pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("postgres: read schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("postgres: scan schema_migrations: %w", err)
		}
		applied[v] = true
	}
	return applied, rows.Err()
}
