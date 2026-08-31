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

func TestResolve_TenantOverrideBeatsThePublishedRate(t *testing.T) {
	// A negotiated enterprise rate must win over the published one — and must
	// not reach any other tenant.
	prices := []Price{
		{
			ID: "published", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(2.50)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		},
		{
			ID: "acme-negotiated", Key: Key{TenantID: "acme", Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(1.75)},
			EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
		},
	}
	r := newTestResolver(t, prices)
	at := mustTime(t, "2025-07-01T00:00:00Z")

	got, err := r.Resolve(context.Background(),
		Key{TenantID: "acme", Provider: span.ProviderOpenAI, Model: "gpt-4o"}, at)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "acme-negotiated" {
		t.Errorf("price = %s, want the tenant's own rate", got.ID)
	}

	// Another tenant must not see it.
	got, err = r.Resolve(context.Background(),
		Key{TenantID: "globex", Provider: span.ProviderOpenAI, Model: "gpt-4o"}, at)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != "published" {
		t.Fatalf("price = %s, want the published rate; one tenant's contract must never price another's spend", got.ID)
	}
}

func TestResolve_TenantOnlyModelIsInvisibleToOtherTenants(t *testing.T) {
	// A self-hosted fine-tune only one customer runs.
	prices := []Price{{
		ID: "acme-llama", Key: Key{TenantID: "acme", Provider: "acme-internal", Model: "llama-3-70b-finetuned"},
		Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(0.35), ClassOutput: USDPerMillion(0.90)},
		EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z"),
	}}
	r := newTestResolver(t, prices)
	at := mustTime(t, "2025-07-01T00:00:00Z")
	key := Key{Provider: "acme-internal", Model: "llama-3-70b-finetuned"}

	acme := key
	acme.TenantID = "acme"
	if got, err := r.Resolve(context.Background(), acme, at); err != nil || got.ID != "acme-llama" {
		t.Fatalf("owner got (%v, %v), want the acme-llama price", got.ID, err)
	}

	globex := key
	globex.TenantID = "globex"
	if _, err := r.Resolve(context.Background(), globex, at); !errors.Is(err, ErrPriceNotFound) {
		t.Fatalf("error = %v, want ErrPriceNotFound; a tenant's own model must not price for others", err)
	}
}

func TestResolve_TenantRegionalBeatsTenantGlobalBeatsPublished(t *testing.T) {
	base := map[TokenClass]Rate{ClassInput: USDPerMillion(1)}
	prices := []Price{
		{ID: "published", Key: Key{Provider: span.ProviderBedrock, Model: "m"},
			Rates: base, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
		{ID: "published-region", Key: Key{Provider: span.ProviderBedrock, Model: "m", Region: "eu-west-1"},
			Rates: base, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
		{ID: "tenant", Key: Key{TenantID: "acme", Provider: span.ProviderBedrock, Model: "m"},
			Rates: base, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
		{ID: "tenant-region", Key: Key{TenantID: "acme", Provider: span.ProviderBedrock, Model: "m", Region: "eu-west-1"},
			Rates: base, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
	}
	r := newTestResolver(t, prices)
	at := mustTime(t, "2025-07-01T00:00:00Z")

	for _, tc := range []struct{ tenant, region, want string }{
		{"acme", "eu-west-1", "tenant-region"},
		{"acme", "us-east-1", "tenant"}, // no tenant row for the region
		{"globex", "eu-west-1", "published-region"},
		{"globex", "ap-south-1", "published"},
	} {
		got, err := r.Resolve(context.Background(),
			Key{TenantID: tc.tenant, Provider: span.ProviderBedrock, Model: "m", Region: tc.region}, at)
		if err != nil {
			t.Fatalf("Resolve(%s,%s): %v", tc.tenant, tc.region, err)
		}
		if got.ID != tc.want {
			t.Errorf("Resolve(%s,%s) = %s, want %s", tc.tenant, tc.region, got.ID, tc.want)
		}
	}
}

func TestRefresh_OverlapIsPerTenantNotGlobal(t *testing.T) {
	// A tenant override and the published row it shadows cover the same
	// instant by design. Treating that as an overlap would make overrides
	// impossible.
	prices := []Price{
		{ID: "published", Key: Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates: map[TokenClass]Rate{ClassInput: USDPerMillion(2.5)}, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
		{ID: "acme", Key: Key{TenantID: "acme", Provider: span.ProviderOpenAI, Model: "gpt-4o"},
			Rates: map[TokenClass]Rate{ClassInput: USDPerMillion(1.75)}, EffectiveFrom: mustTime(t, "2025-01-01T00:00:00Z")},
	}
	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) { return prices, nil }), time.Minute, quietLogger())
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
}

func TestParseUSDPerMillion_ExactAndRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Rate
	}{
		{"0", 0},
		{"2.50", 2_500_000_000},
		{"3", 3_000_000_000},
		{"0.075", 75_000_000},
		{"0.000000001", 1},
		{"10000", 10_000_000_000_000},
		{".5", 500_000_000},
	} {
		got, err := ParseUSDPerMillion(tc.in)
		if err != nil {
			t.Fatalf("ParseUSDPerMillion(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ParseUSDPerMillion(%q) = %d, want %d", tc.in, got, tc.want)
		}
		// A float64 path would have already lost 0.075; this proves it did not.
		if back, err := ParseUSDPerMillion(got.FormatUSDPerMillion()); err != nil || back != tc.want {
			t.Errorf("round trip of %q via %q = %d, want %d", tc.in, got.FormatUSDPerMillion(), back, tc.want)
		}
	}
}

func TestParseUSDPerMillion_RejectsWhatItCannotRepresent(t *testing.T) {
	for _, bad := range []string{"", "abc", "-1", "1.2.3", "2.", "1e5", "0.0000000001"} {
		if _, err := ParseUSDPerMillion(bad); !errors.Is(err, ErrBadRate) {
			t.Errorf("ParseUSDPerMillion(%q) error = %v, want ErrBadRate", bad, err)
		}
	}
}

func TestResolve_AMissReloadsTheRateCardOnce(t *testing.T) {
	// Prices are published through one process and applied in another. Without
	// a reload on miss, a customer who has just priced their self-hosted model
	// keeps seeing unpriced spans and concludes the write failed.
	published := []Price{}

	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) {
		return published, nil
	}), time.Hour, quietLogger())

	// A clock the test moves, so the miss-triggered reload is allowed to run
	// rather than being suppressed by its own stampede guard.
	clock := time.Now()
	c.now = func() time.Time { return clock }

	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	r := NewResolver(c)
	key := Key{TenantID: "acme", Provider: "acme-internal", Model: "llama-3-70b-finetuned"}
	at := clock

	if _, err := r.Resolve(context.Background(), key, at); !errors.Is(err, ErrPriceNotFound) {
		t.Fatalf("error = %v, want ErrPriceNotFound before the price exists", err)
	}

	// Someone publishes the price through another process, which refreshes its
	// own cache and cannot reach into this one.
	published = []Price{{
		ID: "acme-llama", Key: key,
		Rates:         map[TokenClass]Rate{ClassInput: USDPerMillion(0.35)},
		EffectiveFrom: at.Add(-time.Hour),
	}}
	clock = clock.Add(MissRefreshInterval + time.Second)

	got, err := r.Resolve(context.Background(), key, at)
	if err != nil {
		t.Fatalf("Resolve after publish: %v", err)
	}
	if got.ID != "acme-llama" {
		t.Fatalf("price = %s, want the newly published one", got.ID)
	}
}

func TestResolve_RepeatedMissesDoNotReloadPerSpan(t *testing.T) {
	var loads int
	c := NewCache(RepositoryFunc(func(context.Context) ([]Price, error) {
		loads++
		return nil, nil
	}), time.Hour, quietLogger())
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	r := NewResolver(c)

	before := loads
	for i := 0; i < 50; i++ {
		_, _ = r.Resolve(context.Background(),
			Key{Provider: span.ProviderOpenAI, Model: "never-priced"}, time.Now())
	}
	if loads != before {
		t.Fatalf("%d reloads for 50 misses within the interval; want none", loads-before)
	}
}
