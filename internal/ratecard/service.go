// Package ratecard is the administrative surface over the rate card.
//
// It exists as its own package because internal/pricing is domain code and is
// held pure by the import boundaries in .golangci.yml — it may not import
// net/http, and the cost calculator must stay testable with no transport in
// the graph. The rules for what a price means live there; the HTTP surface for
// managing one lives here.
package ratecard

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// Store is the pricing store as this package needs it.
//
// Declared here with the consumer. The read side of pricing declares its own,
// narrower interface in internal/pricing; a writer has no business being on
// the interface the enricher depends on.
type Store interface {
	CreatePrice(ctx context.Context, p pricing.Price) error
	ListPricesForTenant(ctx context.Context, tenantID string) ([]pricing.Price, error)
}

// Refresher lets a write take effect without waiting out the cache TTL.
type Refresher interface {
	Refresh(ctx context.Context) error
}

// Sentinel errors owned by this package.
var (
	ErrNoTenant   = errors.New("ratecard: tenant is required")
	ErrNoProvider = errors.New("ratecard: provider is required")
	ErrNoModel    = errors.New("ratecard: model is required")
	ErrNoRates    = errors.New("ratecard: at least an input rate is required")
	ErrBackdated  = errors.New("ratecard: effective_from is too far in the past")
)

// MaxBackdate bounds how far a new price may reach backwards.
//
// Backdating is legitimate — a contract signed today often starts last month —
// but an unbounded one silently rewrites the cost of spans that were already
// invoiced. A year is generous for the legitimate case and short enough that
// rewriting history is a deliberate act with a visible boundary.
const MaxBackdate = 365 * 24 * time.Hour

// NewPrice is a request to open an effective period.
type NewPrice struct {
	Provider string
	Model    string
	Region   string

	// Rates are decimal strings of dollars per million tokens, keyed by token
	// class: {"input": "2.50", "output": "10.00"}. Strings, because this is
	// where a rate crosses into the system and a float64 would already have
	// lost it.
	Rates map[string]string

	EffectiveFrom time.Time
	EffectiveTo   time.Time
	Source        string
}

// Service validates and applies rate card changes.
type Service struct {
	store Store
	cache Refresher
	now   func() time.Time
	newID func() string
}

// NewService builds the rate card admin service. The cache is optional;
// when supplied, a write refreshes it so the change takes effect at once.
func NewService(store Store, cache Refresher) *Service {
	return &Service{
		store: store,
		cache: cache,
		now:   time.Now,
		newID: newID,
	}
}

// Create opens a new effective period for a tenant, superseding whatever was
// open for the same key.
//
// tenantID comes from the authenticated principal and is never read from the
// request. A caller who can name the tenant a price belongs to can reprice
// another customer's spend.
func (s *Service) Create(ctx context.Context, tenantID string, in NewPrice) (pricing.Price, error) {
	if strings.TrimSpace(tenantID) == "" {
		return pricing.Price{}, ErrNoTenant
	}

	provider := span.ParseProvider(in.Provider)
	if provider == span.ProviderUnknown {
		return pricing.Price{}, fmt.Errorf("%w: %q is not a usable provider name", ErrNoProvider, in.Provider)
	}
	if strings.TrimSpace(in.Model) == "" {
		return pricing.Price{}, ErrNoModel
	}
	if len(in.Rates) == 0 {
		return pricing.Price{}, ErrNoRates
	}

	rates := make(map[pricing.TokenClass]pricing.Rate, len(in.Rates))
	for name, raw := range in.Rates {
		class, ok := parseClass(name)
		if !ok {
			return pricing.Price{}, fmt.Errorf("pricing: unknown token class %q; expected one of %v",
				name, pricing.Classes)
		}
		rate, err := pricing.ParseUSDPerMillion(raw)
		if err != nil {
			return pricing.Price{}, fmt.Errorf("%s: %w", name, err)
		}
		rates[class] = rate
	}

	effectiveFrom := in.EffectiveFrom
	if effectiveFrom.IsZero() {
		effectiveFrom = s.now().UTC()
	}
	if s.now().Sub(effectiveFrom) > MaxBackdate {
		return pricing.Price{}, fmt.Errorf("%w: %s is more than %s ago, and spans that old may already be invoiced",
			ErrBackdated, effectiveFrom.Format(time.RFC3339), MaxBackdate)
	}

	price := pricing.Price{
		ID: s.newID(),
		Key: pricing.Key{
			TenantID: tenantID,
			Provider: provider,
			Model:    in.Model,
			Region:   in.Region,
		}.Normalise(),
		Rates:         rates,
		Currency:      "USD",
		EffectiveFrom: effectiveFrom.UTC(),
		EffectiveTo:   in.EffectiveTo.UTC(),
		Source:        strings.TrimSpace(in.Source),
	}
	if in.EffectiveTo.IsZero() {
		price.EffectiveTo = time.Time{}
	}

	// Validate before writing: the same rules the resolver applies, so an
	// invalid rate card is refused at the door rather than at the next refresh.
	if err := price.Validate(); err != nil {
		return pricing.Price{}, err
	}

	if err := s.store.CreatePrice(ctx, price); err != nil {
		return pricing.Price{}, err
	}

	// Take effect now rather than at the next TTL. A customer who has just
	// corrected a rate and still sees the old number assumes the write failed.
	if s.cache != nil {
		if err := s.cache.Refresh(ctx); err != nil {
			return price, fmt.Errorf("ratecard: price stored but the in-process rate card did not reload: %w", err)
		}
	}
	return price, nil
}

// List returns the tenant's overrides plus the published rows they shadow.
func (s *Service) List(ctx context.Context, tenantID string) ([]pricing.Price, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrNoTenant
	}
	return s.store.ListPricesForTenant(ctx, tenantID)
}

func parseClass(name string) (pricing.TokenClass, bool) {
	c := pricing.TokenClass(strings.ToLower(strings.TrimSpace(name)))
	for _, known := range pricing.Classes {
		if c == known {
			return c, true
		}
	}
	return "", false
}

func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "price-" + time.Now().UTC().Format("20060102150405.000000000")
	}
	return "price-" + hex.EncodeToString(b[:])
}
