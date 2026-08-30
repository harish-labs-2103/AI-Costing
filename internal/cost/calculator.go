// Package cost turns usage and a rate card into money.
//
// Calculate is a pure function. It performs no I/O, takes no context, and
// touches no clock. That is deliberate and it is the most important
// constraint in this repository: this is the code that decides whether the
// dashboard matches the invoice, so it must be auditable against recorded
// provider payloads with nothing else running. The moment it needs a database
// connection to answer a question, nobody can prove it is right.
package cost

import (
	"errors"
	"fmt"

	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// Amount is money in nanodollars (1e-9 USD).
//
// Fixed point, not float. Sub-cent per-span amounts summed over billions of
// spans must add up exactly, and "the total moved when we recomputed it" is
// the failure this product exists to prevent.
type Amount int64

// USD renders the amount as dollars. Display only — never re-enter arithmetic
// through this.
func (a Amount) USD() float64 { return float64(a) / float64(pricing.NanosPerUSD) }

func (a Amount) String() string { return fmt.Sprintf("$%.9f", a.USD()) }

// Confidence records how much the number can be trusted. It is carried all
// the way to the UI, because a cost figure without its provenance is a claim
// the product cannot defend during a billing dispute.
type Confidence string

const (
	// ConfidenceExact: provider-reported tokens, every class priced.
	ConfidenceExact Confidence = "exact"
	// ConfidenceEstimated: tokens were counted locally, not by the provider.
	ConfidenceEstimated Confidence = "estimated"
	// ConfidenceIncomplete: some class had tokens but no published rate. The
	// total is a lower bound, and the missing classes are named.
	ConfidenceIncomplete Confidence = "incomplete"
	// ConfidenceUnknown: no usage at all. The total is zero because nothing
	// could be computed, NOT because the call was free.
	ConfidenceUnknown Confidence = "unknown"
)

// Sentinel errors owned by this package.
var (
	// ErrUsageUnknown is returned alongside a zero, unknown-confidence Cost.
	// Both are returned so a caller can persist the fact that the span was
	// unpriceable, and so no caller can silently treat it as $0.
	ErrUsageUnknown = errors.New("cost: usage was not reported; cost is unknown, not zero")

	ErrTokensOutOfRange = errors.New("cost: token count outside supported range")
	ErrRateOutOfRange   = errors.New("cost: rate outside supported range")
	ErrPriceMismatch    = errors.New("cost: price does not govern this span time")
)

// Bounds that keep the fixed-point arithmetic provably free of overflow. Both
// are orders of magnitude beyond anything a real call produces; exceeding them
// means the input is corrupt, and a corrupt input must fail loudly rather than
// wrap around into a negative bill.
const (
	maxTokensPerClass int64 = 1_000_000_000       // 1e9 tokens in one call
	maxRate           int64 = 1_000_000_000_000_0 // $10,000 per million tokens
)

// Cost is the priced breakdown of one call.
type Cost struct {
	Total    Amount
	ByClass  map[pricing.TokenClass]Amount
	Currency string

	Confidence Confidence

	// PriceID and PriceSource pin the exact rate card row used, so any line
	// item can be traced back to a published rate months later.
	PriceID     string
	PriceSource string

	// UnpricedClasses names token classes that had a non-zero count and no
	// rate. Non-empty means Total is a lower bound.
	UnpricedClasses []pricing.TokenClass
}

// Calculate prices usage against a rate card entry.
//
// The caller is responsible for having resolved p for the span's own
// timestamp; passing a price whose effective period does not cover the call is
// a programming error and is rejected rather than silently applied.
func Calculate(s span.Span, p pricing.Price) (Cost, error) {
	c := Cost{
		ByClass:     make(map[pricing.TokenClass]Amount, len(pricing.Classes)),
		Currency:    "USD",
		PriceID:     p.ID,
		PriceSource: p.Source,
	}

	if !s.StartTime.IsZero() && !p.ActiveAt(s.StartTime) {
		return Cost{Confidence: ConfidenceUnknown}, fmt.Errorf(
			"%w: price %s does not cover %s", ErrPriceMismatch, p.ID, s.StartTime)
	}

	u := s.Usage
	if u.Source == span.UsageAbsent {
		c.Confidence = ConfidenceUnknown
		return c, ErrUsageUnknown
	}
	if err := u.Validate(); err != nil {
		return Cost{Confidence: ConfidenceUnknown}, err
	}

	tokens := map[pricing.TokenClass]int64{
		pricing.ClassInput:      u.InputTokens,
		pricing.ClassOutput:     u.OutputTokens,
		pricing.ClassCacheRead:  u.CacheReadTokens,
		pricing.ClassCacheWrite: u.CacheWriteTokens,
	}

	// Reasoning tokens are deliberately absent from this map. They are billed
	// as output and are already inside OutputTokens; adding a line for them
	// double-charges every reasoning-model call.

	var total Amount
	for _, class := range pricing.Classes {
		n := tokens[class]
		if n == 0 {
			continue
		}
		rate, ok := p.RateFor(class)
		if !ok {
			c.UnpricedClasses = append(c.UnpricedClasses, class)
			continue
		}
		amt, err := classCost(n, rate)
		if err != nil {
			return Cost{Confidence: ConfidenceUnknown}, fmt.Errorf("%s: %w", class, err)
		}
		c.ByClass[class] = amt
		total += amt
	}
	c.Total = total

	switch {
	case len(c.UnpricedClasses) > 0:
		c.Confidence = ConfidenceIncomplete
	case u.Source == span.UsageEstimated:
		c.Confidence = ConfidenceEstimated
	default:
		c.Confidence = ConfidenceExact
	}
	return c, nil
}

// classCost computes tokens * rate / 1e6 in nanodollars, rounding half up.
//
// The multiplication is split around the division so the intermediate never
// overflows int64 at the documented bounds: a naive tokens*rate wraps at about
// 9.2e18, which is reachable with a large context window and a premium rate,
// and a wrapped multiply produces a negative charge rather than an error.
func classCost(tokens int64, rate pricing.Rate) (Amount, error) {
	if tokens < 0 || tokens > maxTokensPerClass {
		return 0, fmt.Errorf("%w: %d", ErrTokensOutOfRange, tokens)
	}
	if rate < 0 || int64(rate) > maxRate {
		return 0, fmt.Errorf("%w: %d", ErrRateOutOfRange, int64(rate))
	}

	unit := pricing.TokensPerRateUnit
	whole := (tokens / unit) * int64(rate)
	rem := (tokens % unit) * int64(rate)

	frac := rem / unit
	// Round half up on the discarded remainder.
	if (rem%unit)*2 >= unit {
		frac++
	}
	return Amount(whole + frac), nil
}

// Zero reports whether the cost is a computed zero rather than an unknown.
func (c Cost) Zero() bool { return c.Total == 0 && c.Confidence != ConfidenceUnknown }

// Priced reports whether this cost may be summed into a billable total.
func (c Cost) Priced() bool {
	return c.Confidence == ConfidenceExact || c.Confidence == ConfidenceEstimated
}
