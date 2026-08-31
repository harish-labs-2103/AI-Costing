package ratecard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

type fakeStore struct {
	created []pricing.Price
	err     error
	all     []pricing.Price
}

func (f *fakeStore) CreatePrice(_ context.Context, p pricing.Price) error {
	if f.err != nil {
		return f.err
	}
	f.created = append(f.created, p)
	return nil
}

func (f *fakeStore) ListPricesForTenant(_ context.Context, tenantID string) ([]pricing.Price, error) {
	out := []pricing.Price{}
	for _, p := range f.all {
		if p.Key.TenantID == "" || p.Key.TenantID == tenantID {
			out = append(out, p)
		}
	}
	return out, nil
}

type countingRefresher struct{ n int }

func (c *countingRefresher) Refresh(context.Context) error { c.n++; return nil }

func newSvc(t *testing.T) (*Service, *fakeStore, *countingRefresher) {
	t.Helper()
	store := &fakeStore{}
	cache := &countingRefresher{}
	svc := NewService(store, cache)
	svc.now = func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	svc.newID = func() string { return "price-test" }
	return svc, store, cache
}

func validRequest() NewPrice {
	return NewPrice{
		Provider: "acme-internal",
		Model:    "llama-3-70b-finetuned",
		Rates:    map[string]string{"input": "0.35", "output": "0.90"},
		Source:   "internal GPU cost model v3",
	}
}

func TestCreate_PricesACustomerModelForThatCustomerOnly(t *testing.T) {
	svc, store, _ := newSvc(t)

	got, err := svc.Create(context.Background(), "acme", validRequest())
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.Key.TenantID != "acme" {
		t.Errorf("TenantID = %q, want acme", got.Key.TenantID)
	}
	if got.Key.Provider != span.Provider("acme-internal") {
		t.Errorf("Provider = %q, want the custom name preserved", got.Key.Provider)
	}
	if got.Rates[pricing.ClassInput] != 350_000_000 {
		t.Errorf("input rate = %d nanos, want 350000000 ($0.35/M exactly)", got.Rates[pricing.ClassInput])
	}
	if len(store.created) != 1 || store.created[0].Key.TenantID != "acme" {
		t.Fatalf("stored %+v", store.created)
	}
}

func TestCreate_TenantComesFromTheCallerNotTheBody(t *testing.T) {
	// There is no tenant field on NewPrice on purpose. A caller who can name
	// the tenant a price belongs to can reprice another customer's spend.
	svc, store, _ := newSvc(t)
	if _, err := svc.Create(context.Background(), "acme", validRequest()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if store.created[0].Key.TenantID != "acme" {
		t.Fatal("the stored price is not owned by the calling tenant")
	}
	if _, err := svc.Create(context.Background(), "", validRequest()); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("error = %v, want ErrNoTenant", err)
	}
}

func TestCreate_RefreshesSoTheWriteTakesEffectImmediately(t *testing.T) {
	// A customer who corrects a rate and still sees the old number assumes the
	// write failed.
	svc, _, cache := newSvc(t)
	if _, err := svc.Create(context.Background(), "acme", validRequest()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if cache.n != 1 {
		t.Errorf("rate card refreshed %d times, want 1", cache.n)
	}
}

func TestCreate_RejectsRatesItCannotRepresentExactly(t *testing.T) {
	svc, _, _ := newSvc(t)
	in := validRequest()
	in.Rates = map[string]string{"input": "0.0000000001"}

	if _, err := svc.Create(context.Background(), "acme", in); !errors.Is(err, pricing.ErrBadRate) {
		t.Fatalf("error = %v, want ErrBadRate rather than a silently rounded rate", err)
	}
}

func TestCreate_RejectsAnUnknownTokenClass(t *testing.T) {
	svc, _, _ := newSvc(t)
	in := validRequest()
	in.Rates = map[string]string{"input": "1", "embeddings": "2"}

	_, err := svc.Create(context.Background(), "acme", in)
	if err == nil || !strings.Contains(err.Error(), "unknown token class") {
		t.Fatalf("error = %v, want an unknown token class rejection", err)
	}
}

func TestCreate_RequiresAnInputRate(t *testing.T) {
	svc, _, _ := newSvc(t)
	in := validRequest()
	in.Rates = map[string]string{"output": "1.00"}

	if _, err := svc.Create(context.Background(), "acme", in); !errors.Is(err, pricing.ErrNoRates) {
		t.Fatalf("error = %v, want ErrNoRates", err)
	}
}

func TestCreate_BoundsBackdating(t *testing.T) {
	// Backdating a contract is legitimate; silently repricing spans that were
	// invoiced two years ago is not.
	svc, _, _ := newSvc(t)
	in := validRequest()
	in.EffectiveFrom = time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)

	if _, err := svc.Create(context.Background(), "acme", in); !errors.Is(err, ErrBackdated) {
		t.Fatalf("error = %v, want ErrBackdated", err)
	}
}

func TestCreate_RejectsAProviderNameThatCannotBeAKey(t *testing.T) {
	svc, _, _ := newSvc(t)
	in := validRequest()
	in.Provider = "not a valid; provider"

	if _, err := svc.Create(context.Background(), "acme", in); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("error = %v, want ErrNoProvider", err)
	}
}

func TestCreate_SurfacesAnOverlapRatherThanSwallowingIt(t *testing.T) {
	svc, store, _ := newSvc(t)
	store.err = pricing.ErrOverlappingPrices

	if _, err := svc.Create(context.Background(), "acme", validRequest()); !errors.Is(err, pricing.ErrOverlappingPrices) {
		t.Fatalf("error = %v, want ErrOverlappingPrices", err)
	}
}

func TestList_ShowsOverridesAndWhatTheyShadow(t *testing.T) {
	svc, store, _ := newSvc(t)
	store.all = []pricing.Price{
		{ID: "published", Key: pricing.Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"}},
		{ID: "acme", Key: pricing.Key{TenantID: "acme", Provider: span.ProviderOpenAI, Model: "gpt-4o"}},
		{ID: "globex", Key: pricing.Key{TenantID: "globex", Provider: span.ProviderOpenAI, Model: "gpt-4o"}},
	}

	got, err := svc.List(context.Background(), "acme")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d prices, want the published row and acme's override", len(got))
	}
	for _, p := range got {
		if p.Key.TenantID == "globex" {
			t.Fatal("another tenant's price is visible")
		}
	}
}
