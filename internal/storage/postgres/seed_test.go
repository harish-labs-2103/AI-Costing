package postgres

import (
	"context"
	"strings"
	"testing"
)

// The guard runs before the client is touched, so a nil client is safe here
// and keeps the test free of a database.
func TestSeedDevTenant_RefusesUnlessDevelopmentIsDeclared(t *testing.T) {
	for _, env := range []string{
		"",            // AICOST_ENV was never set — nobody declared an intent
		"production",  //
		"prod",        //
		"staging",     //
		"Development", // case matters; this is a security interlock, not a hint
	} {
		t.Run("env="+env, func(t *testing.T) {
			err := SeedDevTenant(context.Background(), nil, env, "acme", "ingest", "query")
			if err == nil {
				t.Fatalf("seeding was allowed with AICOST_ENV=%q; known-value keys must never "+
					"be creatable outside a declared development host", env)
			}
			if !strings.Contains(err.Error(), "AICOST_ENV") {
				t.Errorf("error should name the variable an operator has to fix: %v", err)
			}
		})
	}
}

func TestSeedDevTenant_RequiresBothKeys(t *testing.T) {
	if err := SeedDevTenant(context.Background(), nil, "development", "acme", "", "query"); err == nil {
		t.Fatal("want an error when a key is missing")
	}
}
