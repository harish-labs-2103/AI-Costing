package pricing

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return v
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestResolver(t *testing.T, prices []Price) *Resolver {
	t.Helper()
	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) {
		return prices, nil
	}), time.Minute, quietLogger())
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	return NewResolver(c)
}

func TestResolve_PicksPeriodActiveAtSpanTime(t *testing.T) {
	// The whole point of effective dating: a span from before the price cut
	// must still price at the old rate when it is replayed.
	old := Price{
		ID:  "p-old",
		Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
		Rates: map[TokenClass]Rate{
			ClassInput: USDPerMillion(5.00), ClassOutput: USDPerMillion(15.00),
		},
		EffectiveFrom: mustTime(t, "2024-05-13T00:00:00Z"),
		EffectiveTo:   mustTime(t, "2024-08-06T00:00:00Z"),
	}
	current := Price{
		ID:  "p-current",
		Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
		Rates: map[TokenClass]Rate{
			ClassInput: USDPerMillion(2.50), ClassOutput: USDPerMillion(10.00),
		},
		EffectiveFrom: mustTime(t, "2024-08-06T00:00:00Z"),
	}
	r := newTestResolver(t, []Price{current, old})
	ctx := context.Background()
	key := Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"}

	got, err := r.Resolve(ctx, key, mustTime(t, "2024-07-01T12:00:00Z"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "p-old" {
		t.Errorf("price = %s, want p-old for a span before the change", got.ID)
	}

	got, err = r.Resolve(ctx, key, mustTime(t, "2025-01-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "p-current" {
		t.Errorf("price = %s, want p-current", got.ID)
	}
}

func TestResolve_EffectiveIntervalIsHalfOpen(t *testing.T) {
	// At exactly the changeover instant the new price applies, and only the
	// new price. Closed intervals match both rows here, and which one wins
	// then depends on iteration order.
	prices := []Price{
		{
			ID: "before", Key: Key{Provider: span.ProviderOpenAI, Model: "m"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(1)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
			EffectiveTo:   mustTime(t, "2025-06-01T00:00:00Z"),
		},
		{
			ID: "after", Key: Key{Provider: span.ProviderOpenAI, Model: "m"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(2)},
			EffectiveFrom: mustTime(t, "2025-06-01T00:00:00Z"),
		},
	}
	r := newTestResolver(t, prices)

	got, err := r.Resolve(context.Background(),
		Key{Provider: span.ProviderOpenAI, Model: "m"}, mustTime(t, "2025-06-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "after" {
		t.Errorf("price at the boundary instant = %s, want after", got.ID)
	}
}

func TestResolve_RegionalPriceBeatsGlobal(t *testing.T) {
	prices := []Price{
		{
			ID: "global", Key: Key{Provider: span.ProviderBedrock, Model: "anthropic.claude-sonnet-4-20250514-v1:0"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(3.00)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		},
		{
			ID: "apne1", Key: Key{Provider: span.ProviderBedrock, Model: "anthropic.claude-sonnet-4-20250514-v1:0", Region: "ap-northeast-1"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(3.60)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		},
	}
	r := newTestResolver(t, prices)
	at := mustTime(t, "2025-07-01T00:00:00Z")

	got, err := r.Resolve(context.Background(), Key{
		Provider: span.ProviderBedrock,
		Model:    "anthropic.claude-sonnet-4-20250514-v1:0",
		Region:   "ap-northeast-1",
	}, at)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "apne1" {
		t.Errorf("price = %s, want the regional row", got.ID)
	}

	// A region with no specific row falls back to the published global rate.
	got, err = r.Resolve(context.Background(), Key{
		Provider: span.ProviderBedrock,
		Model:    "anthropic.claude-sonnet-4-20250514-v1:0",
		Region:   "us-east-1",
	}, at)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "global" {
		t.Errorf("price = %s, want the global row", got.ID)
	}
}

func TestResolve_StripsBedrockInferenceProfilePrefix(t *testing.T) {
	// Cross-region inference profiles prefix the model id with a geography.
	// Same model, same rate. Without normalisation every customer using them
	// gets a zero-cost dashboard.
	prices := []Price{{
		ID: "sonnet", Key: Key{Provider: span.ProviderBedrock, Model: "anthropic.claude-sonnet-4-20250514-v1:0"},
		Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(3.00)},
		EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
	}}
	r := newTestResolver(t, prices)

	got, err := r.Resolve(context.Background(), Key{
		Provider: span.ProviderBedrock,
		Model:    "us.anthropic.claude-sonnet-4-20250514-v1:0",
	}, mustTime(t, "2025-07-01T00:00:00Z"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "sonnet" {
		t.Errorf("price = %s, want sonnet", got.ID)
	}
}

func TestResolve_UnknownModelIsAnErrorNotAGuess(t *testing.T) {
	r := newTestResolver(t, []Price{{
		ID: "known", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
		Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(2.50)},
		EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
	}})

	_, err := r.Resolve(context.Background(),
		Key{Provider: span.ProviderOpenAI, Model: "gpt-5-turbo-imaginary"},
		mustTime(t, "2025-07-01T00:00:00Z"))
	if !errors.Is(err, ErrPriceNotFound) {
		t.Fatalf("error = %v, want ErrPriceNotFound", err)
	}
}

func TestResolve_BeforeAnyEffectivePeriodIsNotFound(t *testing.T) {
	r := newTestResolver(t, []Price{{
		ID: "p", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
		Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(2.50)},
		EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
	}})

	_, err := r.Resolve(context.Background(),
		Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"}, mustTime(t, "2024-01-01T00:00:00Z"))
	if !errors.Is(err, ErrPriceNotFound) {
		t.Fatalf("error = %v, want ErrPriceNotFound", err)
	}
}

func TestRefresh_RejectsOverlappingPeriods(t *testing.T) {
	// A rate card with two rows covering the same instant prices
	// non-deterministically. Reject the snapshot; keep serving the last good
	// one.
	overlapping := []Price{
		{
			ID: "a", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(2.50)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		},
		{
			ID: "b", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(3.00)},
			EffectiveFrom: mustTime(t, "2025-03-01T00:00:00Z"),
		},
	}
	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) {
		return overlapping, nil
	}), time.Minute, quietLogger())

	if err := c.Refresh(context.Background()); !errors.Is(err, ErrOverlappingPrices) {
		t.Fatalf("error = %v, want ErrOverlappingPrices", err)
	}
	if c.Loaded() {
		t.Error("an invalid snapshot must not become the served snapshot")
	}
}

func TestRefresh_RejectsPriceWithoutInputRate(t *testing.T) {
	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) {
		return []Price{{
			ID: "x", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates:         map[TokenClass]Rate{ClassOutput: USDPerMillion(10)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		}}, nil
	}), time.Minute, quietLogger())

	if err := c.Refresh(context.Background()); !errors.Is(err, ErrNoRates) {
		t.Fatalf("error = %v, want ErrNoRates", err)
	}
}

func TestUSDPerMillion_RoundTrip(t *testing.T) {
	for _, usd := range []float64{0.075, 2.50, 3.00, 15.00, 0.0000625} {
		if got := USDPerMillion(usd).USD(); got != usd {
			t.Errorf("USDPerMillion(%v).USD() = %v", usd, got)
		}
	}
}
