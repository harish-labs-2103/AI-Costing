// Package migrations embeds the SQL schema and parses it into ordered steps.
//
// Embedded rather than read from disk: a migration binary that needs its .sql
// files mounted next to it is one bad container image away from a service that
// starts against a schema it was not built for.
package migrations

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
)

// FS holds every migration file, embedded at build time.
//
//go:embed clickhouse/*.sql postgres/*.sql
var FS embed.FS

// Dialects.
const (
	ClickHouse = "clickhouse"
	Postgres   = "postgres"
)

// Direction of a migration step.
type Direction string

const (
	Up   Direction = "up"
	Down Direction = "down"
)

// Migration is one numbered step.
type Migration struct {
	Version int
	Name    string
	File    string

	// Statements are split because neither driver accepts a multi-statement
	// string: pgx's extended protocol rejects it outright, and ClickHouse's
	// HTTP interface executes only the first.
	Statements []string
}

// Load returns the migrations for a dialect, ordered by version.
func Load(dialect string, dir Direction) ([]Migration, error) {
	entries, err := fs.ReadDir(FS, dialect)
	if err != nil {
		return nil, fmt.Errorf("migrations: read %s: %w", dialect, err)
	}

	suffix := "." + string(dir) + ".sql"
	var out []Migration
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, suffix) {
			continue
		}

		version, title, err := parseName(name, suffix)
		if err != nil {
			return nil, err
		}

		raw, err := fs.ReadFile(FS, dialect+"/"+name)
		if err != nil {
			return nil, fmt.Errorf("migrations: read %s: %w", name, err)
		}

		out = append(out, Migration{
			Version:    version,
			Name:       title,
			File:       name,
			Statements: Split(string(raw)),
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	if dir == Down {
		// Undo in reverse: a table cannot be dropped before the view that
		// selects from it.
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, nil
}

func parseName(name, suffix string) (version int, title string, err error) {
	base := strings.TrimSuffix(name, suffix)
	parts := strings.SplitN(base, "_", 2)
	if len(parts) != 2 {
		return 0, "", fmt.Errorf("migrations: %q is not <version>_<name>%s", name, suffix)
	}
	version, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, "", fmt.Errorf("migrations: %q has a non-numeric version: %w", name, err)
	}
	return version, parts[1], nil
}

// Split breaks a migration file into individual statements.
//
// Line comments are stripped first so that a semicolon inside a comment does
// not terminate a statement. This is deliberately not a SQL parser: migration
// files are ours, they are reviewed, and none of them contain a semicolon
// inside a string literal. If one ever does, this function is the thing to
// fix, and the test suite is where that will be noticed.
func Split(sql string) []string {
	var cleaned strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		cleaned.WriteString(line)
		cleaned.WriteString("\n")
	}

	var out []string
	for _, stmt := range strings.Split(cleaned.String(), ";") {
		if stmt = strings.TrimSpace(stmt); stmt != "" {
			out = append(out, stmt)
		}
	}
	return out
}
