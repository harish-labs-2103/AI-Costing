package postgres

import (
	"context"
	"fmt"
)

// SeedDevTenant creates a tenant and a pair of API keys for local development.
//
// Guarded on env so a known-value key cannot be created in a real deployment.
// A seeded credential that reaches production is a permanent backdoor, and the
// only reliable defence is that the code path refuses to run there.
func SeedDevTenant(ctx context.Context, c *Client, env, tenantID, ingestKey, queryKey string) error {
	if env != "development" && env != "test" {
		return fmt.Errorf("postgres: refusing to seed a development tenant in env %q", env)
	}
	if tenantID == "" || ingestKey == "" || queryKey == "" {
		return fmt.Errorf("postgres: seed requires a tenant id and both keys")
	}

	store := NewTenantStore(c)
	if err := store.CreateTenant(ctx, tenantID, tenantID+" (development)"); err != nil {
		return err
	}
	if err := store.CreateAPIKey(ctx, tenantID+"-ingest", tenantID, "local ingest", "ingest", ingestKey); err != nil {
		return err
	}
	if err := store.CreateAPIKey(ctx, tenantID+"-query", tenantID, "local query", "query", queryKey); err != nil {
		return err
	}

	c.log.Info("development tenant seeded", "tenant_id", tenantID)
	return nil
}
