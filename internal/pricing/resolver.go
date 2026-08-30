package pricing

import (
	"context"
	"fmt"
	"time"
)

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
// Resolution order, most specific first:
//
//  1. provider + model + region — the only correct answer for Bedrock/Azure
//  2. provider + model, region-agnostic — how OpenAI and Anthropic publish
//
// Falling back from a regional miss to the global rate is safe in this
// direction only: a region-specific row always wins if one exists.
func (r *Resolver) Resolve(ctx context.Context, k Key, at time.Time) (Price, error) {
	if err := ctx.Err(); err != nil {
		return Price{}, err
	}
	k = k.Normalise()

	if k.Region != "" {
		if p, ok := r.cache.Lookup(k, at); ok {
			return p, nil
		}
	}

	global := Key{Provider: k.Provider, Model: k.Model}
	if p, ok := r.cache.Lookup(global, at); ok {
		return p, nil
	}

	if !r.cache.Loaded() {
		return Price{}, fmt.Errorf("pricing: rate card not loaded yet: %w", ErrPriceNotFound)
	}
	return Price{}, fmt.Errorf("%w: %s at %s", ErrPriceNotFound, k, at.Format(time.RFC3339))
}

// SnapshotAge exposes rate card staleness so callers can record it on the
// spans they enrich.
func (r *Resolver) SnapshotAge() time.Duration { return r.cache.Age() }
