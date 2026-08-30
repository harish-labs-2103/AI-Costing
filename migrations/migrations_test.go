package migrations

import "testing"

func TestLoad_OrdersUpByVersionAndDownInReverse(t *testing.T) {
	for _, dialect := range []string{ClickHouse, Postgres} {
		up, err := Load(dialect, Up)
		if err != nil {
			t.Fatalf("Load(%s, up): %v", dialect, err)
		}
		if len(up) == 0 {
			t.Fatalf("no up migrations for %s", dialect)
		}
		for i := 1; i < len(up); i++ {
			if up[i].Version <= up[i-1].Version {
				t.Errorf("%s up migrations out of order: %v then %v", dialect, up[i-1].File, up[i].File)
			}
		}

		down, err := Load(dialect, Down)
		if err != nil {
			t.Fatalf("Load(%s, down): %v", dialect, err)
		}
		for i := 1; i < len(down); i++ {
			if down[i].Version >= down[i-1].Version {
				t.Errorf("%s down migrations must run newest first: %v then %v",
					dialect, down[i-1].File, down[i].File)
			}
		}
	}
}

func TestLoad_EveryUpHasADown(t *testing.T) {
	// A migration with no rollback is a migration nobody will dare to deploy
	// on a Friday.
	for _, dialect := range []string{ClickHouse, Postgres} {
		up, _ := Load(dialect, Up)
		down, _ := Load(dialect, Down)

		have := make(map[int]bool, len(down))
		for _, m := range down {
			have[m.Version] = true
		}
		for _, m := range up {
			if !have[m.Version] {
				t.Errorf("%s migration %d (%s) has no down file", dialect, m.Version, m.Name)
			}
		}
	}
}

func TestSplit_IgnoresSemicolonsInComments(t *testing.T) {
	stmts := Split(`
-- a comment with a semicolon; and more text
CREATE TABLE a (x Int64);
CREATE TABLE b (y Int64);
`)
	if len(stmts) != 2 {
		t.Fatalf("got %d statements, want 2: %#v", len(stmts), stmts)
	}
}

func TestSplit_ParsesEveryEmbeddedFile(t *testing.T) {
	for _, dialect := range []string{ClickHouse, Postgres} {
		for _, dir := range []Direction{Up, Down} {
			ms, err := Load(dialect, dir)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			for _, m := range ms {
				if len(m.Statements) == 0 {
					t.Errorf("%s produced no statements", m.File)
				}
			}
		}
	}
}
