//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/cost"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/query"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
)

// queryServer wires the API exactly as cmd/apiserver does, so the test
// exercises the authentication and scope checks a customer actually meets.
func queryServer(t *testing.T, s *stack) http.Handler {
	t.Helper()

	inner := http.NewServeMux()
	query.NewHandler(query.NewService(s.ch), s.log).Routes(inner)

	mux := http.NewServeMux()
	mux.Handle("/v1/costs/", httpx.Chain(inner,
		httpx.Authenticate(postgres.NewTenantStore(s.pg), httpx.ScopeQuery, s.log),
	))
	return httpx.Chain(mux, httpx.RequestID(), httpx.Recover(s.log))
}

func seedSpan(t *testing.T, s *stack, at time.Time, spanID, model, agent, customer string, nanos int64) {
	t.Helper()

	sp := span.Span{
		TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: spanID,
		Name: "chat " + model, StartTime: at, EndTime: at.Add(time.Second),
		Status: span.StatusOK,
	}
	sp.ApplyAttributes(map[string]string{
		span.AttrSystem:            "openai",
		span.AttrOperationName:     "chat",
		span.AttrRequestModel:      model,
		span.AttrResponseModel:     model,
		span.AttrUsageInputTokens:  "1000",
		span.AttrUsageOutputTokens: "500",
		attribution.KeyTenantID:    tenantID,
		attribution.KeyAgentID:     agent,
		attribution.KeyCustomerID:  customer,
		attribution.KeyEnvironment: "production",
	})

	rec := cost.Record{
		Span:        sp,
		Attribution: attribution.FromSpan(sp),
		Cost: cost.Cost{
			Total:      cost.Amount(nanos),
			ByClass:    map[pricing.TokenClass]cost.Amount{pricing.ClassInput: cost.Amount(nanos)},
			Currency:   "USD",
			Confidence: cost.ConfidenceExact,
			PriceID:    "p-seed",
		},
		EnrichedAt:    at,
		SchemaVersion: cost.SchemaVersion,
	}
	if err := s.ch.WriteRecords(context.Background(), []cost.Record{rec}); err != nil {
		t.Fatalf("seed span: %v", err)
	}
}

func get(t *testing.T, h http.Handler, path, key string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestQueryAPI_BreakdownByModel(t *testing.T) {
	s := newStack(t)
	h := queryServer(t, s)

	at := time.Now().UTC().Add(-30 * time.Minute)
	seedSpan(t, s, at, "aaaa000000000001", "gpt-4o", "research", "cust-1", 10_000_000)
	seedSpan(t, s, at.Add(time.Minute), "aaaa000000000002", "gpt-4o", "research", "cust-1", 5_000_000)
	seedSpan(t, s, at.Add(2*time.Minute), "aaaa000000000003", "gpt-4o-mini", "summarise", "cust-2", 1_000_000)

	rec, body := get(t, h, "/v1/costs/breakdown?group_by=model&granularity=hour", queryKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	groups, _ := body["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2: %s", len(groups), rec.Body.String())
	}

	first, _ := groups[0].(map[string]any)
	key, _ := first["key"].(map[string]any)
	totals, _ := first["totals"].(map[string]any)

	if key["model"] != "gpt-4o" {
		t.Errorf("first group = %v, want gpt-4o (most expensive first)", key)
	}
	// Money crosses the wire as a string so a browser cannot round it.
	if totals["cost_nanos"] != "15000000" {
		t.Errorf("cost_nanos = %v, want the string \"15000000\"", totals["cost_nanos"])
	}
	if totals["cost_usd"] != "0.015000000" {
		t.Errorf("cost_usd = %v, want 0.015000000", totals["cost_usd"])
	}
}

func TestQueryAPI_IngestKeyCannotReadCosts(t *testing.T) {
	// The keys customers deploy into their applications end up in config
	// repositories and CI logs. They must not also read the cost data.
	s := newStack(t)
	h := queryServer(t, s)

	rec, _ := get(t, h, "/v1/costs/summary", ingestKey)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestQueryAPI_RejectsUnauthenticatedAndUnknownKeys(t *testing.T) {
	s := newStack(t)
	h := queryServer(t, s)

	if rec, _ := get(t, h, "/v1/costs/summary", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no key: status = %d, want 401", rec.Code)
	}
	if rec, _ := get(t, h, "/v1/costs/summary", "not-a-real-key"); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad key: status = %d, want 401", rec.Code)
	}
}

func TestQueryAPI_TimeseriesBucketsByGranularity(t *testing.T) {
	s := newStack(t)
	h := queryServer(t, s)

	now := time.Now().UTC()
	seedSpan(t, s, now.Add(-90*time.Minute), "bbbb000000000001", "gpt-4o", "research", "cust-1", 3_000_000)
	seedSpan(t, s, now.Add(-20*time.Minute), "bbbb000000000002", "gpt-4o", "research", "cust-1", 4_000_000)

	rec, body := get(t, h, "/v1/costs/timeseries?granularity=hour", queryKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	buckets, _ := body["buckets"].([]any)
	if len(buckets) != 2 {
		t.Fatalf("buckets = %d, want 2 (the spans are an hour apart): %s", len(buckets), rec.Body.String())
	}
}

func TestQueryAPI_RejectsAnUnboundedRange(t *testing.T) {
	s := newStack(t)
	h := queryServer(t, s)

	rec, _ := get(t, h, "/v1/costs/summary?from=2015-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", queryKey)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != httpx.ContentTypeProblem {
		t.Errorf("Content-Type = %q, want %q", ct, httpx.ContentTypeProblem)
	}
}
