// Package pricing owns what a token costs and when that was true.
//
// Prices are effective-dated, never mutated in place. A provider price change
// is a new row with a new EffectiveFrom, because a span from last Tuesday must
// still price at last Tuesday's rate when it is replayed — an UPDATE would
// rewrite history and make yesterday's invoice unreproducible.
package pricing

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// TokenClass is a separately-billed category of token. Providers bill cached
// reads, cache writes and completions at different multiples of the input
// rate, so a single "price per token" cannot express any real rate card.
type TokenClass string

const (
	ClassInput      TokenClass = "input"
	ClassOutput     TokenClass = "output"
	ClassCacheRead  TokenClass = "cache_read"
	ClassCacheWrite TokenClass = "cache_write"
)

// Classes is the canonical iteration order. Fixed so that cost breakdowns and
// their hashes are stable across processes.
var Classes = []TokenClass{ClassInput, ClassOutput, ClassCacheRead, ClassCacheWrite}

// Rate is nanodollars (1e-9 USD) per 1,000,000 tokens.
//
// Integers, not floats. A rate card of $0.075 per million and a bill summed
// over a hundred million spans is exactly the shape where float64 drift shows
// up as a cent of unexplained variance per tenant per day, and "unexplained"
// is the one thing this product cannot ship.
type Rate int64

// NanosPerUSD is the fixed-point scale used for all money in this system.
const NanosPerUSD int64 = 1_000_000_000

// TokensPerRateUnit is the denominator baked into Rate: rates are quoted per
// million tokens because that is how every provider publishes them.
const TokensPerRateUnit int64 = 1_000_000

// USDPerMillion builds a Rate from a published price such as 3.00 ($/1M).
// Used by seeds, fixtures and the pricing admin path — never in the hot path.
func USDPerMillion(usd float64) Rate {
	return Rate(math.Round(usd * float64(NanosPerUSD)))
}

// USD renders the rate as dollars per million tokens, for display and logs.
func (r Rate) USD() float64 { return float64(r) / float64(NanosPerUSD) }

func (r Rate) String() string { return fmt.Sprintf("$%.6f/1M", r.USD()) }

// Sentinel errors owned by this package.
var (
	ErrPriceNotFound       = errors.New("pricing: no price for model at that time")
	ErrNoRates             = errors.New("pricing: price has no rates")
	ErrNegativeRate        = errors.New("pricing: negative rate")
	ErrBadEffectivity      = errors.New("pricing: effective_to precedes effective_from")
	ErrUnsupportedCurrency = errors.New("pricing: unsupported currency")
	ErrOverlappingPrices   = errors.New("pricing: overlapping effective periods for the same key")
)

// Key identifies a rate card entry. Region is part of the key because Bedrock
// and Azure charge differently for the same model in different regions.
type Key struct {
	Provider span.Provider
	Model    string
	Region   string
}

func (k Key) String() string {
	if k.Region == "" {
		return string(k.Provider) + "/" + k.Model
	}
	return string(k.Provider) + "/" + k.Model + "@" + k.Region
}

// Normalise canonicalises a key for lookup.
//
// Bedrock cross-region inference profiles prefix the model id with a
// geography ("us.anthropic.claude-sonnet-4-20250514-v1:0"). It is the same
// model at the same rate, routed differently. Without stripping it, every
// customer using inference profiles — which is most of them — gets
// ErrPriceNotFound and a zero-cost dashboard.
func (k Key) Normalise() Key {
	k.Model = strings.ToLower(strings.TrimSpace(k.Model))
	k.Region = strings.ToLower(strings.TrimSpace(k.Region))

	if k.Provider == span.ProviderBedrock {
		for _, geo := range []string{"us.", "eu.", "apac.", "us-gov."} {
			if strings.HasPrefix(k.Model, geo) {
				k.Model = strings.TrimPrefix(k.Model, geo)
				break
			}
		}
	}
	return k
}

// Price is one effective-dated rate card entry.
//
// The interval is half-open: [EffectiveFrom, EffectiveTo). A zero EffectiveTo
// means "still current". Half-open avoids the midnight double-match that
// closed intervals produce on the day a price changes.
type Price struct {
	ID       string
	Key      Key
	Rates    map[TokenClass]Rate
	Currency string

	EffectiveFrom time.Time
	EffectiveTo   time.Time

	// Source is provenance: where this rate came from, so a disputed line on
	// an invoice can be traced to a published page or a signed contract.
	Source string
}

// ActiveAt reports whether p governs a span that occurred at t.
func (p Price) ActiveAt(t time.Time) bool {
	if t.Before(p.EffectiveFrom) {
		return false
	}
	if p.EffectiveTo.IsZero() {
		return true
	}
	return t.Before(p.EffectiveTo)
}

// RateFor returns the rate for a class. A missing class is reported as
// missing rather than defaulted to zero: a model with no published cache rate
// is a pricing gap to fix, not a free cache.
func (p Price) RateFor(c TokenClass) (Rate, bool) {
	r, ok := p.Rates[c]
	return r, ok
}

// Validate rejects rate cards that would silently misprice.
func (p Price) Validate() error {
	if len(p.Rates) == 0 {
		return fmt.Errorf("%w: %s", ErrNoRates, p.Key)
	}
	for class, r := range p.Rates {
		if r < 0 {
			return fmt.Errorf("%w: %s %s = %d", ErrNegativeRate, p.Key, class, r)
		}
	}
	if _, ok := p.Rates[ClassInput]; !ok {
		return fmt.Errorf("%w: %s has no input rate", ErrNoRates, p.Key)
	}
	if p.Currency != "" && p.Currency != "USD" {
		return fmt.Errorf("%w: %q", ErrUnsupportedCurrency, p.Currency)
	}
	if !p.EffectiveTo.IsZero() && !p.EffectiveTo.After(p.EffectiveFrom) {
		return fmt.Errorf("%w: %s [%s, %s)", ErrBadEffectivity, p.Key,
			p.EffectiveFrom.Format(time.RFC3339), p.EffectiveTo.Format(time.RFC3339))
	}
	return nil
}
