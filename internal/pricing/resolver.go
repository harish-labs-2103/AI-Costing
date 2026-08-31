package pricing

import (
	"context"
	"fmt"
	"time"
)

// MissRefreshInterval bounds how often a price miss may trigger a rate card
// reload. Short enough that a newly published price is picked up while the
// person who published it is still watching; long enough that an unpriced
// model does not put a query on every span.
const MissRefreshInterval = 15 * time.Second

// Resolver answers "what did this model cost at this instant".
//
// It never guesses. A model with no rate card entry returns ErrPriceNotFound
// and the span is stored with its cost marked unknown. The alternative —
// falling back to a similar model's rate — produces a dashboard that is
// confidently wrong, which is worse than one that is visibly incomplete.
type Resolver struct {
	cache *Cache
}

// NewResolver wraps a cache. The cache owns freshness; the resolver owns
// lookup policy.
func NewResolver(c *Cache) *Resolver { return &Resolver{cache: c} }

// Resolve finds the price governing a call to key at time at.
//
// Most specific wins, in this order:
//
//  1. the tenant's own rate for this model in this region
//  2. the tenant's own rate for this model, any region
//  3. the published rate for this model in this region
//  4. the published rate for this model, any region
//
// The tenant ladder exists so a customer can price a model nobody else runs —
// a fine-tune, a self-hosted Llama — and so a negotiated enterprise rate can
// override the published one without either escaping to another tenant.
//
// The fallback only ever moves from specific to general. A regional row always
// beats a region-agnostic one, and a tenant row always beats the published
// one; nothing ever widens from a tenant to another tenant.
func (r *Resolver) Resolve(ctx context.Context, k Key, at time.Time) (Price, error) {
	if err := ctx.Err(); err != nil {
		return Price{}, err
	}
	k = k.Normalise()

	candidates := make([]Key, 0, 4)
	if k.TenantID != "" {
		if k.Region != "" {
			candidates = append(candidates, k)
		}
		candidates = append(candidates, k.Regionless())
	}
	if k.Region != "" {
		candidates = append(candidates, k.Global())
	}
	candidates = append(candidates, k.Global().Regionless())

	for _, candidate := range candidates {
		if p, ok := r.cache.Lookup(candidate, at); ok {
			return p, nil
		}
	}

	// A miss is the one reliable signal that this process's snapshot might be
	// behind. Prices are published through the API server, which refreshes its
	// own cache and cannot reach into this one, so without a reload here a
	// customer who has just priced their self-hosted model watches spans keep
	// arriving as unpriced and concludes the write failed.
	//
	// Bounded by MissRefreshInterval, so a model that genuinely has no price
	// costs one query per interval rather than one per span.
	if refreshed, err := r.cache.RefreshIfStalerThan(ctx, MissRefreshInterval); err == nil && refreshed {
		for _, candidate := range candidates {
			if p, ok := r.cache.Lookup(candidate, at); ok {
				return p, nil
			}
		}
	}

	if !r.cache.Loaded() {
		return Price{}, fmt.Errorf("pricing: rate card not loaded yet: %w", ErrPriceNotFound)
	}
	return Price{}, fmt.Errorf("%w: %s at %s", ErrPriceNotFound, k, at.Format(time.RFC3339))
}

// SnapshotAge exposes rate card staleness so callers can record it on the
// spans they enrich.
func (r *Resolver) SnapshotAge() time.Duration { return r.cache.Age() }
