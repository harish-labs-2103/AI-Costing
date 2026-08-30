package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
)

// TenantStore resolves API keys to principals and reads tenant state.
//
// Implements httpx.Authenticator, whose interface is declared with its
// consumer in internal/httpx.
type TenantStore struct {
	client *Client
}

// NewTenantStore returns the control-plane store.
func NewTenantStore(c *Client) *TenantStore { return &TenantStore{client: c} }

// HashKey derives the stored form of an API key.
//
// SHA-256 of the raw key, not bcrypt: this runs on every ingest request, so it
// must be fast, and an API key is a 256-bit random value rather than a
// human-chosen password — there is no dictionary to slow an attacker down
// against, and nothing for a work factor to buy.
func HashKey(key string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return sum[:]
}

const selectPrincipal = `
	SELECT k.id, k.tenant_id, k.scope
	FROM api_keys k
	JOIN tenants t ON t.id = k.tenant_id
	WHERE k.key_hash = $1
	  AND k.revoked_at IS NULL
	  AND t.status = 'active'`

// Authenticate resolves a presented key.
//
// Unknown key, revoked key and suspended tenant all return the same
// ErrUnauthenticated. Distinguishing them for the caller would turn this
// endpoint into an oracle for probing which keys exist.
func (s *TenantStore) Authenticate(ctx context.Context, key string) (httpx.Principal, error) {
	if strings.TrimSpace(key) == "" {
		return httpx.Principal{}, httpx.ErrUnauthenticated
	}

	var p httpx.Principal
	err := s.client.pool.QueryRow(ctx, selectPrincipal, HashKey(key)).
		Scan(&p.KeyID, &p.TenantID, &p.Scope)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.Principal{}, httpx.ErrUnauthenticated
		}
		return httpx.Principal{}, fmt.Errorf("postgres: authenticate: %w", err)
	}
	return p, nil
}

// TouchKey records that a key was used.
//
// Deliberately separate from Authenticate and fire-and-forget at the call
// site: a write on the authentication path would put every ingest request
// behind a Postgres round trip, and last_used_at being a few seconds stale has
// never mattered to anyone.
func (s *TenantStore) TouchKey(ctx context.Context, keyID string) error {
	_, err := s.client.pool.Exec(ctx,
		`UPDATE api_keys SET last_used_at = now() WHERE id = $1`, keyID)
	if err != nil {
		return fmt.Errorf("postgres: touch key %s: %w", keyID, err)
	}
	return nil
}

// Tenant is control-plane state for one customer.
type Tenant struct {
	ID        string
	Name      string
	Status    string
	CreatedAt time.Time
}

// GetTenant reads one tenant.
func (s *TenantStore) GetTenant(ctx context.Context, id string) (Tenant, error) {
	var t Tenant
	err := s.client.pool.QueryRow(ctx,
		`SELECT id, name, status, created_at FROM tenants WHERE id = $1`, id).
		Scan(&t.ID, &t.Name, &t.Status, &t.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Tenant{}, ErrNotFound
		}
		return Tenant{}, fmt.Errorf("postgres: get tenant %s: %w", id, err)
	}
	return t, nil
}

// CreateTenant registers a tenant. Idempotent on id, so provisioning can be
// retried without a half-created customer.
func (s *TenantStore) CreateTenant(ctx context.Context, id, name string) error {
	_, err := s.client.pool.Exec(ctx,
		`INSERT INTO tenants (id, name) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, name)
	if err != nil {
		return fmt.Errorf("postgres: create tenant %s: %w", id, err)
	}
	return nil
}

// CreateAPIKey stores the hash of a key. The raw key is the caller's to keep;
// nothing in this system can recover it afterwards, which is the point.
func (s *TenantStore) CreateAPIKey(ctx context.Context, id, tenantID, name, scope, rawKey string) error {
	_, err := s.client.pool.Exec(ctx,
		`INSERT INTO api_keys (id, tenant_id, key_hash, name, scope)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (id) DO NOTHING`,
		id, tenantID, HashKey(rawKey), name, scope)
	if err != nil {
		return fmt.Errorf("postgres: create api key for %s: %w", tenantID, err)
	}
	return nil
}

// ErrNotFound is returned when a control-plane row does not exist.
var ErrNotFound = errors.New("postgres: not found")

var _ httpx.Authenticator = (*TenantStore)(nil)
