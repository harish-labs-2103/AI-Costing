package pricing

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Cache is an in-process snapshot of the rate card, refreshed from the
// repository on a TTL.
//
// Two deliberate choices:
//
//   - A refresh that fails serves the previous snapshot rather than erroring.
//     Prices change monthly; Postgres being briefly unreachable must not turn
//     into an hour of uncosted spans, which is unrecoverable data loss.
//   - A refresh that returns an invalid rate card is rejected wholesale. A
//     partially-applied snapshot with overlapping effective periods would
//     misprice non-deterministically depending on map iteration order, and
//     "the number changed when we re-ran it" is fatal for a cost product.
type Cache struct {
	repo Repository
	ttl  time.Duration
	now  func() time.Time
	log  *slog.Logger

	mu       sync.RWMutex
	byKey    map[Key][]Price // sorted by EffectiveFrom, newest first
	loadedAt time.Time

	// refreshing serialises refreshes so a cold cache under load issues one
	// query, not one per in-flight span.
	refreshing sync.Mutex
}

// NewCache builds an empty cache. Call Refresh before serving, and Run to keep
// it warm.
func NewCache(repo Repository, ttl time.Duration, log *slog.Logger) *Cache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	return &Cache{
		repo:  repo,
		ttl:   ttl,
		now:   time.Now,
		log:   log,
		byKey: map[Key][]Price{},
	}
}

// Refresh reloads the rate card. Safe for concurrent use.
func (c *Cache) Refresh(ctx context.Context) error {
	c.refreshing.Lock()
	defer c.refreshing.Unlock()

	prices, err := c.repo.ListPrices(ctx)
	if err != nil {
		return fmt.Errorf("pricing: load rate card: %w", err)
	}

	index, err := indexPrices(prices)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.byKey = index
	c.loadedAt = c.now()
	c.mu.Unlock()

	c.log.Info("pricing rate card loaded", "keys", len(index), "rows", len(prices))
	return nil
}

// Run refreshes on the TTL until ctx is cancelled. A failed refresh is logged
// and the previous snapshot is kept.
func (c *Cache) Run(ctx context.Context) {
	t := time.NewTicker(c.ttl)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Refresh(ctx); err != nil {
				c.log.Error("pricing refresh failed, serving previous snapshot",
					"error", err, "snapshot_age", c.Age().String())
			}
		}
	}
}

// RefreshIfStalerThan reloads the rate card only if the served snapshot is
// older than d, and reports whether it did.
//
// This is what makes a newly published price take effect in a process that did
// not handle the write. Each service holds its own in-memory snapshot, so an
// operator who adds a rate through the API server would otherwise watch the
// enricher keep recording spans as unpriced until its TTL happened to elapse —
// and would reasonably conclude the write had failed.
//
// The interval is the stampede guard. A model that genuinely has no price
// misses on every span, and without a floor each of those would issue its own
// query.
func (c *Cache) RefreshIfStalerThan(ctx context.Context, d time.Duration) (bool, error) {
	if c.Age() < d {
		return false, nil
	}
	if err := c.Refresh(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// Age is how long ago the served snapshot was loaded. Exported so the enricher
// can surface staleness on enriched spans rather than hiding it.
func (c *Cache) Age() time.Duration {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.loadedAt.IsZero() {
		return 0
	}
	return c.now().Sub(c.loadedAt)
}

// Loaded reports whether any snapshot has been successfully loaded.
func (c *Cache) Loaded() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return !c.loadedAt.IsZero()
}

// Lookup returns the price active for an exact key at a point in time.
func (c *Cache) Lookup(k Key, at time.Time) (Price, bool) {
	c.mu.RLock()
	prices := c.byKey[k.Normalise()]
	c.mu.RUnlock()

	// Sorted newest-first, so the first match is the most recent period
	// covering the instant.
	for i := range prices {
		if prices[i].ActiveAt(at) {
			return prices[i], true
		}
	}
	return Price{}, false
}

// Snapshot returns every price for a key, newest period first. For the
// pricing admin surface and for debugging a disputed line item.
func (c *Cache) Snapshot(k Key) []Price {
	c.mu.RLock()
	defer c.mu.RUnlock()
	src := c.byKey[k.Normalise()]
	out := make([]Price, len(src))
	copy(out, src)
	return out
}

// indexPrices validates and groups a rate card by key.
func indexPrices(prices []Price) (map[Key][]Price, error) {
	index := make(map[Key][]Price, len(prices))
	for i := range prices {
		p := prices[i]
		if err := p.Validate(); err != nil {
			return nil, err
		}
		k := p.Key.Normalise()
		p.Key = k
		index[k] = append(index[k], p)
	}

	for k, ps := range index {
		sort.Slice(ps, func(i, j int) bool {
			return ps[i].EffectiveFrom.After(ps[j].EffectiveFrom)
		})
		// Adjacent periods must not overlap. Sorted newest-first, ps[i] starts
		// at or after ps[i+1] starts, so the only possible overlap is ps[i+1]
		// ending after ps[i] begins.
		for i := 0; i+1 < len(ps); i++ {
			older := ps[i+1]
			newer := ps[i]
			if older.EffectiveTo.IsZero() || older.EffectiveTo.After(newer.EffectiveFrom) {
				return nil, fmt.Errorf("%w: %s (%s and %s)", ErrOverlappingPrices,
					k, older.ID, newer.ID)
			}
		}
		index[k] = ps
	}
	return index, nil
}
