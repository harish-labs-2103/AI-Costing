package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
)

type recordingReader struct {
	got Query
}

func (r *recordingReader) Timeseries(_ context.Context, q Query) ([]Bucket, error) {
	r.got = q
	return nil, nil
}
func (r *recordingReader) Breakdown(_ context.Context, q Query) ([]Group, error) {
	r.got = q
	return nil, nil
}
func (r *recordingReader) Summary(_ context.Context, q Query) (Summary, error) {
	r.got = q
	return Summary{}, nil
}

func TestNormalise_RejectsAQueryWithoutATenant(t *testing.T) {
	// Nothing downstream re-checks this. A Query with an empty tenant that
	// reached the SQL builder would read every customer's data.
	q := Query{From: time.Now().Add(-time.Hour), To: time.Now()}
	if err := q.Normalise(); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("error = %v, want ErrNoTenant", err)
	}
}

func TestNormalise_RejectsUnknownGroupByRatherThanPassingItToSQL(t *testing.T) {
	q := Query{TenantID: "acme", GroupBy: []Dimension{"model; DROP TABLE spans"}}
	if err := q.Normalise(); !errors.Is(err, ErrUnknownDimension) {
		t.Fatalf("error = %v, want ErrUnknownDimension", err)
	}
}

func TestParseDimension_AllowlistOnly(t *testing.T) {
	if d, err := ParseDimension("Model"); err != nil || d != DimModel {
		t.Errorf("ParseDimension(Model) = %q, %v", d, err)
	}
	if _, err := ParseDimension("cost_total_nanos"); !errors.Is(err, ErrUnknownDimension) {
		t.Errorf("error = %v, want ErrUnknownDimension for a non-dimension column", err)
	}
}

func TestNormalise_BoundsTheTimeRange(t *testing.T) {
	q := Query{
		TenantID: "acme",
		From:     time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		To:       time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := q.Normalise(); !errors.Is(err, ErrRangeTooLarge) {
		t.Fatalf("error = %v, want ErrRangeTooLarge", err)
	}
}

func TestNormalise_AppliesDefaults(t *testing.T) {
	q := Query{TenantID: "acme"}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if q.Granularity != GranularityDay {
		t.Errorf("Granularity = %q, want day", q.Granularity)
	}
	if q.Limit != DefaultLimit {
		t.Errorf("Limit = %d, want %d", q.Limit, DefaultLimit)
	}
	if q.To.Sub(q.From) != 7*24*time.Hour {
		t.Errorf("default range = %s, want 168h", q.To.Sub(q.From))
	}
}

func TestNormalise_ClampsAnOversizedLimit(t *testing.T) {
	q := Query{TenantID: "acme", Limit: 1_000_000}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if q.Limit != MaxLimit {
		t.Errorf("Limit = %d, want it clamped to %d", q.Limit, MaxLimit)
	}
}

func TestService_NormalisesBeforeReachingTheReader(t *testing.T) {
	r := &recordingReader{}
	svc := NewService(r)

	if _, err := svc.Summary(context.Background(), Query{TenantID: "acme"}); err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if r.got.Limit == 0 || r.got.Granularity == "" || r.got.From.IsZero() {
		t.Fatalf("reader received an un-normalised query: %+v", r.got)
	}
}

func TestService_BreakdownRequiresADimension(t *testing.T) {
	svc := NewService(&recordingReader{})
	if _, err := svc.Breakdown(context.Background(), Query{TenantID: "acme"}); err == nil {
		t.Fatal("want an error for a breakdown with no group-by")
	}
}

func TestNeedsRawSpans_RollupServesHourlyAndCoarser(t *testing.T) {
	q := Query{TenantID: "acme", Granularity: GranularityHour, GroupBy: []Dimension{DimModel, DimAgent}}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if q.NeedsRawSpans() {
		t.Error("an hourly, rollup-keyed query must be answered from the rollup")
	}
}

// --- HTTP surface -----------------------------------------------------------

func TestFormatUSD_NeverGoesThroughAFloat(t *testing.T) {
	for _, tc := range []struct {
		nanos int64
		want  string
	}{
		{0, "0.000000000"},
		{1, "0.000000001"},
		{27_440_000, "0.027440000"},
		{1_000_000_000, "1.000000000"},
		{9_007_199_254_740_993, "9007199.254740993"}, // past 2^53; a float loses this
	} {
		if got := formatUSD(tc.nanos); got != tc.want {
			t.Errorf("formatUSD(%d) = %q, want %q", tc.nanos, got, tc.want)
		}
	}
}

func TestHandler_ThereIsNoTenantParameterToOverride(t *testing.T) {
	r := &recordingReader{}
	h := NewHandler(NewService(r), nil)

	mux := http.NewServeMux()
	h.Routes(mux)

	req := httptest.NewRequest(http.MethodGet, "/v1/costs/summary?tenant_id=globex", nil)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), httpx.Principal{TenantID: "acme", Scope: httpx.ScopeQuery}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if r.got.TenantID != "acme" {
		t.Fatalf("TenantID = %q, want acme", r.got.TenantID)
	}
}

func TestHandler_RejectsAnUnknownGroupByAsABadRequest(t *testing.T) {
	h := NewHandler(NewService(&recordingReader{}), nil)
	mux := http.NewServeMux()
	h.Routes(mux)

	req := httptest.NewRequest(http.MethodGet, "/v1/costs/breakdown?group_by=cost_total_nanos", nil)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), httpx.Principal{TenantID: "acme"}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandler_ParsesRepeatedAndCommaSeparatedFilters(t *testing.T) {
	r := &recordingReader{}
	h := NewHandler(NewService(r), nil)
	mux := http.NewServeMux()
	h.Routes(mux)

	req := httptest.NewRequest(http.MethodGet,
		"/v1/costs/breakdown?group_by=model&model=gpt-4o,gpt-4o-mini&model=claude-sonnet-4", nil)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), httpx.Principal{TenantID: "acme"}))
	mux.ServeHTTP(httptest.NewRecorder(), req)

	if len(r.got.Filters.Models) != 3 {
		t.Fatalf("models = %v, want three", r.got.Filters.Models)
	}
}

func TestHandler_CostNanosIsAStringOnTheWire(t *testing.T) {
	h := NewHandler(NewService(&recordingReader{}), nil)
	mux := http.NewServeMux()
	h.Routes(mux)

	req := httptest.NewRequest(http.MethodGet, "/v1/costs/summary", nil)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), httpx.Principal{TenantID: "acme"}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body struct {
		Totals struct {
			CostNanos json.RawMessage `json:"cost_nanos"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(string(body.Totals.CostNanos), `"`) {
		t.Errorf("cost_nanos = %s, want a JSON string so browsers cannot round it", body.Totals.CostNanos)
	}
}

func TestNeedsRawSpans_ForceIsHonoured(t *testing.T) {
	q := Query{TenantID: "acme", Granularity: GranularityDay, ForceRawSpans: true}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if !q.NeedsRawSpans() {
		t.Error("ForceRawSpans must bypass the rollup so a disputed number can be checked")
	}
}
