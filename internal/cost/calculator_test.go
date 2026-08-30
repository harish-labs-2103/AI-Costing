package cost

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// fixture is the golden-case shape in testdata/. Each file pairs a recorded
// provider payload with the rate card that was in force and the exact amount
// the invoice should show. Every mispricing that ever reaches production is
// expected to arrive here as a new file and never regress.
type fixture struct {
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Provider      span.Provider   `json:"provider"`
	RequestModel  string          `json:"request_model"`
	ResponseModel string          `json:"response_model"`
	Region        string          `json:"region"`
	Streaming     bool            `json:"streaming"`
	OccurredAt    time.Time       `json:"occurred_at"`
	Response      json.RawMessage `json:"response"`

	Price struct {
		ID                 string             `json:"id"`
		Source             string             `json:"source"`
		EffectiveFrom      time.Time          `json:"effective_from"`
		RatesUSDPerMillion map[string]float64 `json:"rates_usd_per_million"`
	} `json:"price"`

	Expect struct {
		UsageAbsent bool `json:"usage_absent"`
		Usage       struct {
			InputTokens      int64  `json:"input_tokens"`
			OutputTokens     int64  `json:"output_tokens"`
			CacheReadTokens  int64  `json:"cache_read_tokens"`
			CacheWriteTokens int64  `json:"cache_write_tokens"`
			ReasoningTokens  int64  `json:"reasoning_tokens"`
			Source           string `json:"source"`
		} `json:"usage"`
		CostNanosByClass map[string]int64 `json:"cost_nanos_by_class"`
		TotalNanos       int64            `json:"total_nanos"`
		Confidence       string           `json:"confidence"`
	} `json:"expect"`
}

func (f fixture) price() pricing.Price {
	rates := make(map[pricing.TokenClass]pricing.Rate, len(f.Price.RatesUSDPerMillion))
	for class, usd := range f.Price.RatesUSDPerMillion {
		rates[pricing.TokenClass(class)] = pricing.USDPerMillion(usd)
	}
	return pricing.Price{
		ID:            f.Price.ID,
		Key:           pricing.Key{Provider: f.Provider, Model: f.ResponseModel, Region: f.Region}.Normalise(),
		Rates:         rates,
		Currency:      "USD",
		EffectiveFrom: f.Price.EffectiveFrom,
		Source:        f.Price.Source,
	}
}

func loadFixtures(t *testing.T) []fixture {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	if err != nil {
		t.Fatalf("glob testdata: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no fixtures in testdata/; the calculator must never be unwitnessed")
	}

	out := make([]fixture, 0, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var f fixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		if f.Name == "" {
			f.Name = filepath.Base(p)
		}
		out = append(out, f)
	}
	return out
}

// TestCalculate_AgainstRecordedProviderPayloads is the audit. It runs with no
// database, no clock and no network: payload in, dollars out.
func TestCalculate_AgainstRecordedProviderPayloads(t *testing.T) {
	for _, f := range loadFixtures(t) {
		t.Run(f.Name, func(t *testing.T) {
			usage, parseErr := span.ParseUsage(f.Provider, f.Response)
			if f.Expect.UsageAbsent {
				if !errors.Is(parseErr, span.ErrUsageAbsent) {
					t.Fatalf("parse error = %v, want ErrUsageAbsent", parseErr)
				}
			} else if parseErr != nil {
				t.Fatalf("ParseUsage: %v", parseErr)
			}

			s := span.Span{
				TraceID:       "trace-fixture",
				SpanID:        "span-fixture",
				Provider:      f.Provider,
				RequestModel:  f.RequestModel,
				ResponseModel: f.ResponseModel,
				Region:        f.Region,
				Streaming:     f.Streaming,
				StartTime:     f.OccurredAt,
				EndTime:       f.OccurredAt.Add(time.Second),
				Usage:         usage,
			}

			if !f.Expect.UsageAbsent {
				got := s.Usage
				want := f.Expect.Usage
				if got.InputTokens != want.InputTokens ||
					got.OutputTokens != want.OutputTokens ||
					got.CacheReadTokens != want.CacheReadTokens ||
					got.CacheWriteTokens != want.CacheWriteTokens ||
					got.ReasoningTokens != want.ReasoningTokens {
					t.Fatalf("usage = %+v, want %+v", got, want)
				}
				if string(got.Source) != want.Source {
					t.Errorf("usage source = %q, want %q", got.Source, want.Source)
				}
			}

			c, err := Calculate(s, f.price())
			if f.Expect.UsageAbsent {
				if !errors.Is(err, ErrUsageUnknown) {
					t.Fatalf("Calculate error = %v, want ErrUsageUnknown", err)
				}
			} else if err != nil {
				t.Fatalf("Calculate: %v", err)
			}

			if int64(c.Total) != f.Expect.TotalNanos {
				t.Errorf("total = %d nanos (%s), want %d nanos",
					c.Total, c.Total, f.Expect.TotalNanos)
			}
			if string(c.Confidence) != f.Expect.Confidence {
				t.Errorf("confidence = %q, want %q", c.Confidence, f.Expect.Confidence)
			}
			for class, want := range f.Expect.CostNanosByClass {
				if got := int64(c.ByClass[pricing.TokenClass(class)]); got != want {
					t.Errorf("%s cost = %d nanos, want %d", class, got, want)
				}
			}
			for class, got := range c.ByClass {
				if _, ok := f.Expect.CostNanosByClass[string(class)]; !ok && got != 0 {
					t.Errorf("unexpected charge for %s: %d nanos", class, got)
				}
			}
		})
	}
}

func priceWith(rates map[pricing.TokenClass]pricing.Rate) pricing.Price {
	return pricing.Price{
		ID:            "p-test",
		Key:           pricing.Key{Provider: span.ProviderOpenAI, Model: "test"},
		Rates:         rates,
		Currency:      "USD",
		EffectiveFrom: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func spanWith(u span.Usage) span.Span {
	return span.Span{
		TraceID: "t", SpanID: "s",
		Provider: span.ProviderOpenAI, RequestModel: "test",
		StartTime: time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC),
		Usage:     u,
	}
}

func TestCalculate_ReasoningTokensAreNotChargedTwice(t *testing.T) {
	// Reasoning tokens are already inside OutputTokens. A separate line for
	// them doubles the completion charge on every o-series call.
	s := spanWith(span.Usage{
		InputTokens: 0, OutputTokens: 1000, ReasoningTokens: 900,
		Source: span.UsageReported,
	})
	c, err := Calculate(s, priceWith(map[pricing.TokenClass]pricing.Rate{
		pricing.ClassInput:  pricing.USDPerMillion(1),
		pricing.ClassOutput: pricing.USDPerMillion(10),
	}))
	if err != nil {
		t.Fatalf("Calculate: %v", err)
	}
	if want := int64(10_000_000); int64(c.Total) != want {
		t.Errorf("total = %d, want %d (1000 output tokens at $10/M, reasoning included)", c.Total, want)
	}
}

func TestCalculate_UnknownUsageIsNotZeroCost(t *testing.T) {
	s := spanWith(span.Usage{Source: span.UsageAbsent})
	c, err := Calculate(s, priceWith(map[pricing.TokenClass]pricing.Rate{
		pricing.ClassInput: pricing.USDPerMillion(1),
	}))
	if !errors.Is(err, ErrUsageUnknown) {
		t.Fatalf("error = %v, want ErrUsageUnknown", err)
	}
	if c.Confidence != ConfidenceUnknown {
		t.Errorf("confidence = %q, want %q", c.Confidence, ConfidenceUnknown)
	}
	if c.Zero() {
		t.Error("Zero() must distinguish a computed zero from an unknown")
	}
	if c.Priced() {
		t.Error("an unknown cost must never be summable into a billable total")
	}
}

func TestCalculate_MissingRateForAChargedClassIsIncomplete(t *testing.T) {
	// A model whose cache rate has not been loaded must not report cached
	// tokens as free. The total becomes a lower bound and says so.
	s := spanWith(span.Usage{
		InputTokens: 1000, OutputTokens: 100, CacheReadTokens: 50_000,
		Source: span.UsageReported,
	})
	c, err := Calculate(s, priceWith(map[pricing.TokenClass]pricing.Rate{
		pricing.ClassInput:  pricing.USDPerMillion(1),
		pricing.ClassOutput: pricing.USDPerMillion(2),
	}))
	if err != nil {
		t.Fatalf("Calculate: %v", err)
	}
	if c.Confidence != ConfidenceIncomplete {
		t.Errorf("confidence = %q, want %q", c.Confidence, ConfidenceIncomplete)
	}
	if len(c.UnpricedClasses) != 1 || c.UnpricedClasses[0] != pricing.ClassCacheRead {
		t.Errorf("UnpricedClasses = %v, want [cache_read]", c.UnpricedClasses)
	}
	if c.Priced() {
		t.Error("an incomplete cost must not be summed as if it were exact")
	}
}

func TestCalculate_EstimatedUsageCarriesThroughToConfidence(t *testing.T) {
	s := spanWith(span.Usage{InputTokens: 100, OutputTokens: 10, Source: span.UsageEstimated})
	c, err := Calculate(s, priceWith(map[pricing.TokenClass]pricing.Rate{
		pricing.ClassInput: pricing.USDPerMillion(1), pricing.ClassOutput: pricing.USDPerMillion(2),
	}))
	if err != nil {
		t.Fatalf("Calculate: %v", err)
	}
	if c.Confidence != ConfidenceEstimated {
		t.Errorf("confidence = %q, want %q", c.Confidence, ConfidenceEstimated)
	}
}

func TestCalculate_RejectsPriceThatDoesNotCoverTheSpan(t *testing.T) {
	s := spanWith(span.Usage{InputTokens: 10, Source: span.UsageReported})
	p := priceWith(map[pricing.TokenClass]pricing.Rate{pricing.ClassInput: pricing.USDPerMillion(1)})
	p.EffectiveFrom = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	if _, err := Calculate(s, p); !errors.Is(err, ErrPriceMismatch) {
		t.Fatalf("error = %v, want ErrPriceMismatch", err)
	}
}

func TestClassCost_RoundsHalfUpAndNeverOverflows(t *testing.T) {
	tests := []struct {
		name   string
		tokens int64
		rate   pricing.Rate
		want   Amount
	}{
		{"exact", 1_000_000, pricing.USDPerMillion(2.5), 2_500_000_000},
		{"single token at 2.50/M", 1, pricing.USDPerMillion(2.5), 2500},
		{"rounds half up", 1, pricing.Rate(1_500_000), 2},
		{"rounds down below half", 1, pricing.Rate(1_400_000), 1},
		{"zero tokens", 0, pricing.USDPerMillion(100), 0},
		{"large context, premium rate", 1_000_000_000, pricing.USDPerMillion(10000), 10_000_000_000_000_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := classCost(tt.tokens, tt.rate)
			if err != nil {
				t.Fatalf("classCost: %v", err)
			}
			if got != tt.want {
				t.Errorf("classCost(%d, %d) = %d, want %d", tt.tokens, tt.rate, got, tt.want)
			}
			if got < 0 {
				t.Error("negative charge: arithmetic overflowed")
			}
		})
	}
}

func TestClassCost_RejectsImpossibleInputs(t *testing.T) {
	if _, err := classCost(maxTokensPerClass+1, pricing.USDPerMillion(1)); !errors.Is(err, ErrTokensOutOfRange) {
		t.Errorf("error = %v, want ErrTokensOutOfRange", err)
	}
	if _, err := classCost(-1, pricing.USDPerMillion(1)); !errors.Is(err, ErrTokensOutOfRange) {
		t.Errorf("error = %v, want ErrTokensOutOfRange", err)
	}
	if _, err := classCost(1000, pricing.Rate(maxRate+1)); !errors.Is(err, ErrRateOutOfRange) {
		t.Errorf("error = %v, want ErrRateOutOfRange", err)
	}
}

func TestAmount_USDIsDisplayOnly(t *testing.T) {
	if got := Amount(27_440_000).USD(); got != 0.02744 {
		t.Errorf("USD() = %v, want 0.02744", got)
	}
}
