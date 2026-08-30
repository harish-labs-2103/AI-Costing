//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/enricher"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/query"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
)

// TestOTLPSpanBecomesQueryableCost is the MVP in one test: a span goes in over
// OTLP and comes back out of an aggregate query with the right number of
// dollars against it.
func TestOTLPSpanBecomesQueryableCost(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()

	cache := pricing.NewCache(postgres.NewPriceRepository(s.pg), time.Minute, s.log)
	if err := cache.Refresh(ctx); err != nil {
		t.Fatalf("load rate card: %v", err)
	}

	cfg := config.Enricher{
		BatchSize:     1,
		FlushInterval: config.Duration(50 * time.Millisecond),
		Workers:       1,
		QueueSize:     100,
	}
	svc := enricher.New(pricing.NewResolver(cache), s.ch, cfg, s.log, nil)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	handler := httpx.Chain(
		enricher.NewReceiver(svc, s.log, nil).Handler(),
		httpx.RequestID(),
		httpx.Authenticate(postgres.NewTenantStore(s.pg), httpx.ScopeIngest, s.log),
	)

	at := time.Now().UTC().Add(-5 * time.Minute)
	body := otlpBody(t, at, map[string]string{
		span.AttrSystem:            "openai",
		span.AttrOperationName:     "chat",
		span.AttrRequestModel:      "gpt-4o",
		span.AttrResponseModel:     "gpt-4o-2024-08-06",
		span.AttrUsageInputTokens:  "1000",
		span.AttrUsageOutputTokens: "500",
		attribution.KeyAgentID:     "research-agent",
		attribution.KeyCustomerID:  "cust-7",
		attribution.KeyEnvironment: "production",
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+ingestKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d: %s", rec.Code, rec.Body.String())
	}

	// Seeded rate: gpt-4o-2024-08-06 at $2.50/M input and $10.00/M output.
	// 1000 input + 500 output = 2,500,000 + 5,000,000 nanodollars.
	const wantNanos = int64(7_500_000)

	q := query.Query{
		TenantID: tenantID,
		From:     at.Add(-time.Hour),
		To:       time.Now().UTC().Add(time.Hour),
	}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}

	deadline := time.After(15 * time.Second)
	for {
		sum, err := s.ch.Summary(ctx, q)
		if err != nil {
			t.Fatalf("Summary: %v", err)
		}
		if sum.Spans == 1 {
			if sum.CostNanos != wantNanos {
				t.Fatalf("cost = %d nanos, want %d", sum.CostNanos, wantNanos)
			}
			if sum.UnknownSpans != 0 {
				t.Fatalf("unknown_spans = %d, want 0", sum.UnknownSpans)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatalf("span never became queryable: %+v", sum.Totals)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TestUnknownModelIsStoredWithUnknownCost proves the pipeline keeps evidence
// of a call it cannot price, rather than dropping it.
func TestUnknownModelIsStoredWithUnknownCost(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()

	cache := pricing.NewCache(postgres.NewPriceRepository(s.pg), time.Minute, s.log)
	if err := cache.Refresh(ctx); err != nil {
		t.Fatalf("load rate card: %v", err)
	}

	cfg := config.Enricher{
		BatchSize: 1, FlushInterval: config.Duration(50 * time.Millisecond),
		Workers: 1, QueueSize: 100,
	}
	svc := enricher.New(pricing.NewResolver(cache), s.ch, cfg, s.log, nil)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })

	at := time.Now().UTC().Add(-5 * time.Minute)
	sp := span.Span{
		TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331",
		StartTime: at, EndTime: at.Add(time.Second),
	}
	sp.ApplyAttributes(map[string]string{
		span.AttrSystem:            "openai",
		span.AttrRequestModel:      "gpt-9-unreleased",
		span.AttrUsageInputTokens:  "1000",
		span.AttrUsageOutputTokens: "500",
		attribution.KeyTenantID:    tenantID,
	})

	if _, _, err := svc.Submit(ctx, []span.Span{sp}); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	q := query.Query{TenantID: tenantID, From: at.Add(-time.Hour), To: time.Now().UTC().Add(time.Hour)}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}

	deadline := time.After(15 * time.Second)
	for {
		sum, err := s.ch.Summary(ctx, q)
		if err != nil {
			t.Fatalf("Summary: %v", err)
		}
		if sum.Spans == 1 {
			if sum.UnknownSpans != 1 {
				t.Fatalf("unknown_spans = %d, want 1", sum.UnknownSpans)
			}
			if sum.InputTokens != 1000 {
				t.Fatalf("input_tokens = %d, want 1000 kept for a later reprice", sum.InputTokens)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("unpriced span was never stored")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func otlpBody(t *testing.T, at time.Time, attrs map[string]string) []byte {
	t.Helper()

	kv := make([]*commonpb.KeyValue, 0, len(attrs))
	for k, v := range attrs {
		kv = append(kv, &commonpb.KeyValue{
			Key:   k,
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}},
		})
	}

	traceID, _ := hex.DecodeString("0af7651916cd43dd8448eb211c80319c")
	spanID, _ := hex.DecodeString("b7ad6b7169203331")

	req := &collectorpb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           traceID,
					SpanId:            spanID,
					Name:              "chat gpt-4o",
					StartTimeUnixNano: uint64(at.UnixNano()),
					EndTimeUnixNano:   uint64(at.Add(time.Second).UnixNano()),
					Attributes:        kv,
					Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
				}},
			}},
		}},
	}

	body, err := proto.Marshal(req)
	if err != nil {
		t.Fatalf("marshal otlp: %v", err)
	}
	return body
}
