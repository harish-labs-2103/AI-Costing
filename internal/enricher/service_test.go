package enricher

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/cost"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fakeResolver struct {
	price pricing.Price
	err   error
	age   time.Duration
}

func (f fakeResolver) Resolve(context.Context, pricing.Key, time.Time) (pricing.Price, error) {
	return f.price, f.err
}
func (f fakeResolver) SnapshotAge() time.Duration { return f.age }

type fakeStore struct {
	mu      sync.Mutex
	batches [][]cost.Record
	err     error
}

func (s *fakeStore) WriteRecords(_ context.Context, recs []cost.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	batch := make([]cost.Record, len(recs))
	copy(batch, recs)
	s.batches = append(s.batches, batch)
	return nil
}

func (s *fakeStore) written() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.batches {
		n += len(b)
	}
	return n
}

func testPrice() pricing.Price {
	return pricing.Price{
		ID:  "p-openai-gpt-4o",
		Key: pricing.Key{Provider: span.ProviderOpenAI, Model: "gpt-4o"},
		Rates: map[pricing.TokenClass]pricing.Rate{
			pricing.ClassInput:  pricing.USDPerMillion(2.50),
			pricing.ClassOutput: pricing.USDPerMillion(10.00),
		},
		Currency:      "USD",
		EffectiveFrom: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func testSpan() span.Span {
	s := span.Span{
		TraceID:   "0af7651916cd43dd8448eb211c80319c",
		SpanID:    "b7ad6b7169203331",
		Name:      "chat gpt-4o",
		StartTime: time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC),
		EndTime:   time.Date(2025, 7, 1, 12, 0, 1, 0, time.UTC),
	}
	s.ApplyAttributes(map[string]string{
		span.AttrSystem:            "openai",
		span.AttrOperationName:     "chat",
		span.AttrRequestModel:      "gpt-4o",
		span.AttrUsageInputTokens:  "1000",
		span.AttrUsageOutputTokens: "500",
		attribution.KeyTenantID:    "acme",
		attribution.KeyAgentID:     "research-agent",
	})
	return s
}

func testConfig() config.Enricher {
	return config.Enricher{
		BatchSize:     2,
		FlushInterval: config.Duration(20 * time.Millisecond),
		Workers:       1,
		QueueSize:     8,
	}
}

func TestEnrich_PricesAndAttributes(t *testing.T) {
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)

	rec, err := svc.Enrich(context.Background(), testSpan())
	if err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	// 1000 input at $2.50/M plus 500 output at $10/M.
	if want := int64(2_500_000 + 5_000_000); int64(rec.Cost.Total) != want {
		t.Errorf("total = %d nanos, want %d", rec.Cost.Total, want)
	}
	if rec.Cost.Confidence != cost.ConfidenceExact {
		t.Errorf("confidence = %q, want exact", rec.Cost.Confidence)
	}
	if rec.Attribution.TenantID != "acme" || rec.Attribution.AgentID != "research-agent" {
		t.Errorf("attribution = %+v", rec.Attribution)
	}
	if rec.SchemaVersion != cost.SchemaVersion {
		t.Errorf("schema version = %d, want %d", rec.SchemaVersion, cost.SchemaVersion)
	}
}

func TestEnrich_UnpricedModelIsStoredNotDiscarded(t *testing.T) {
	// Evidence that the call happened is worth more than a clean pipeline.
	// "We have no record of it" is a worse answer than "we could not price it".
	svc := New(fakeResolver{err: pricing.ErrPriceNotFound}, &fakeStore{}, testConfig(), quietLogger(), nil)

	rec, err := svc.Enrich(context.Background(), testSpan())
	if err != nil {
		t.Fatalf("Enrich must not fail for an unknown model: %v", err)
	}
	if rec.Cost.Confidence != cost.ConfidenceUnknown {
		t.Errorf("confidence = %q, want unknown", rec.Cost.Confidence)
	}
	if rec.Cost.Priced() {
		t.Error("an unpriced span must not be summable into a billable total")
	}
	if rec.Span.Usage.InputTokens != 1000 {
		t.Error("usage must survive a pricing miss so the span can be repriced later")
	}
}

func TestEnrich_RejectsSpanWithoutATenant(t *testing.T) {
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)

	s := testSpan()
	delete(s.Attributes, attribution.KeyTenantID)

	if _, err := svc.Enrich(context.Background(), s); !errors.Is(err, attribution.ErrNoTenant) {
		t.Fatalf("error = %v, want ErrNoTenant", err)
	}
}

func TestSubmit_OneBadSpanDoesNotSinkTheBatch(t *testing.T) {
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)

	good := testSpan()
	bad := testSpan()
	bad.SpanID = "" // unidentifiable

	accepted, rejected, err := svc.Submit(context.Background(), []span.Span{good, bad, good})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if accepted != 2 || rejected != 1 {
		t.Errorf("accepted=%d rejected=%d, want 2 and 1", accepted, rejected)
	}
}

func TestSubmit_FullQueueShedsLoadRatherThanDropping(t *testing.T) {
	cfg := testConfig()
	cfg.QueueSize = 1
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, cfg, quietLogger(), nil)
	svc.enqueueTimeout = 5 * time.Millisecond // no Run() draining

	_, _, err := svc.Submit(context.Background(), []span.Span{testSpan(), testSpan(), testSpan()})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("error = %v, want ErrQueueFull so the collector retries", err)
	}
}

func TestRun_FlushesOnBatchSizeAndOnInterval(t *testing.T) {
	store := &fakeStore{}
	svc := New(fakeResolver{price: testPrice()}, store, testConfig(), quietLogger(), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.Run(ctx) }()

	// Two spans fill a batch of two and flush immediately.
	if _, _, err := svc.Submit(ctx, []span.Span{testSpan(), testSpan()}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// A third sits below the batch size and must leave on the interval.
	if _, _, err := svc.Submit(ctx, []span.Span{testSpan()}); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for store.written() < 3 {
		select {
		case <-deadline:
			t.Fatalf("wrote %d records, want 3", store.written())
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()
	<-done
}

func TestRun_DrainsBufferedSpansOnShutdown(t *testing.T) {
	// Spans already accepted from a customer must not be lost because the
	// process was asked to stop.
	cfg := testConfig()
	cfg.BatchSize = 100
	cfg.FlushInterval = config.Duration(time.Hour) // only shutdown can flush
	store := &fakeStore{}
	svc := New(fakeResolver{price: testPrice()}, store, cfg, quietLogger(), nil)

	if _, _, err := svc.Submit(context.Background(), []span.Span{testSpan(), testSpan()}); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.Run(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	<-done

	if got := store.written(); got != 2 {
		t.Fatalf("wrote %d records on shutdown, want 2", got)
	}
}

// --- receiver ---------------------------------------------------------------

func otlpRequest(t *testing.T, attrs map[string]string, resourceAttrs map[string]string) []byte {
	t.Helper()

	toKV := func(m map[string]string) []*commonpb.KeyValue {
		out := make([]*commonpb.KeyValue, 0, len(m))
		for k, v := range m {
			out = append(out, &commonpb.KeyValue{
				Key:   k,
				Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}},
			})
		}
		return out
	}

	traceID, _ := hex.DecodeString("0af7651916cd43dd8448eb211c80319c")
	spanID, _ := hex.DecodeString("b7ad6b7169203331")
	start := time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC)

	req := &collectorpb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: toKV(resourceAttrs)},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Spans: []*tracepb.Span{{
					TraceId:           traceID,
					SpanId:            spanID,
					Name:              "chat gpt-4o",
					StartTimeUnixNano: uint64(start.UnixNano()),
					EndTimeUnixNano:   uint64(start.Add(time.Second).UnixNano()),
					Attributes:        toKV(attrs),
					Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
				}},
			}},
		}},
	}
	body, err := proto.Marshal(req)
	if err != nil {
		t.Fatalf("marshal otlp request: %v", err)
	}
	return body
}

func postTraces(t *testing.T, h http.Handler, body []byte, principal httpx.Principal) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytesReader(body))
	req.Header.Set("Content-Type", contentTypeProto)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), principal))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReceiver_TenantComesFromTheKeyNotThePayload(t *testing.T) {
	// The single most important line in the intake path. A customer who can
	// set aicost.tenant_id on a span can write into another customer's data.
	store := &fakeStore{}
	svc := New(fakeResolver{price: testPrice()}, store, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	body := otlpRequest(t, map[string]string{
		span.AttrSystem:            "openai",
		span.AttrRequestModel:      "gpt-4o",
		span.AttrUsageInputTokens:  "100",
		span.AttrUsageOutputTokens: "10",
		attribution.KeyTenantID:    "victim-tenant",
	}, nil)

	rec := postTraces(t, rc.Handler(), body, httpx.Principal{TenantID: "acme", Scope: httpx.ScopeIngest})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	got := <-svc.queue
	if got.Attribution.TenantID != "acme" {
		t.Fatalf("tenant = %q, want acme; the payload must never choose the tenant", got.Attribution.TenantID)
	}
}

func TestReceiver_IgnoresNonGenAISpans(t *testing.T) {
	// Customers point an entire collector pipeline at this endpoint. HTTP and
	// database spans are not an error, but they are not cost either.
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	body := otlpRequest(t, map[string]string{
		"http.request.method": "GET",
		"url.path":            "/healthz",
	}, nil)

	rec := postTraces(t, rc.Handler(), body, httpx.Principal{TenantID: "acme", Scope: httpx.ScopeIngest})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if len(svc.queue) != 0 {
		t.Errorf("queued %d spans, want 0", len(svc.queue))
	}
}

func TestReceiver_ResourceAttributesAreInherited(t *testing.T) {
	// Environment and service identity are set once on the resource, not on
	// every span. A span that loses them becomes unattributable.
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	body := otlpRequest(t,
		map[string]string{
			span.AttrSystem:            "openai",
			span.AttrRequestModel:      "gpt-4o",
			span.AttrUsageInputTokens:  "100",
			span.AttrUsageOutputTokens: "10",
		},
		map[string]string{
			attribution.KeyEnvironment: "production",
			attribution.KeyAgentID:     "billing-agent",
		})

	if rec := postTraces(t, rc.Handler(), body, httpx.Principal{TenantID: "acme"}); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	got := <-svc.queue
	if got.Attribution.Environment != "production" || got.Attribution.AgentID != "billing-agent" {
		t.Errorf("attribution = %+v, want resource attributes inherited", got.Attribution)
	}
}

func TestReceiver_RejectsUnauthenticatedRequests(t *testing.T) {
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytesReader(otlpRequest(t, nil, nil)))
	rec := httptest.NewRecorder()
	rc.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestReceiver_MalformedBodyIsABadRequestNotAPanic(t *testing.T) {
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	rec := postTraces(t, rc.Handler(), []byte("this is not protobuf"),
		httpx.Principal{TenantID: "acme", Scope: httpx.ScopeIngest})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestReceiver_OTLPJSONHexIDsAreDecodedCorrectly(t *testing.T) {
	// The OTLP/JSON spec requires hex trace and span ids; protojson decodes
	// every bytes field as base64. Handing a hex id to protojson does not
	// fail — 32 hex characters are also valid base64 — it silently produces
	// 24 bytes of unrelated data, and every trace id from every JSON client
	// would be wrong with nothing downstream able to tell.
	svc := New(fakeResolver{price: testPrice()}, &fakeStore{}, testConfig(), quietLogger(), nil)
	rc := NewReceiver(svc, quietLogger(), nil)

	const (
		traceID = "0af7651916cd43dd8448eb211c80319c"
		spanID  = "b7ad6b7169203331"
	)
	start := time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC)

	body := []byte(fmt.Sprintf(`{
	  "resourceSpans": [{
	    "scopeSpans": [{
	      "spans": [{
	        "traceId": %q,
	        "spanId": %q,
	        "name": "chat gpt-4o",
	        "startTimeUnixNano": "%d",
	        "endTimeUnixNano": "%d",
	        "attributes": [
	          {"key": "gen_ai.system", "value": {"stringValue": "openai"}},
	          {"key": "gen_ai.request.model", "value": {"stringValue": "gpt-4o"}},
	          {"key": "gen_ai.usage.input_tokens", "value": {"intValue": "100"}},
	          {"key": "gen_ai.usage.output_tokens", "value": {"intValue": "10"}}
	        ]
	      }]
	    }]
	  }]
	}`, traceID, spanID, start.UnixNano(), start.Add(time.Second).UnixNano()))

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytesReader(body))
	req.Header.Set("Content-Type", contentTypeJSON)
	req = req.WithContext(httpx.WithPrincipal(req.Context(),
		httpx.Principal{TenantID: "acme", Scope: httpx.ScopeIngest}))
	rec := httptest.NewRecorder()
	rc.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	got := <-svc.queue
	if got.Span.TraceID != traceID {
		t.Errorf("TraceID = %q, want %q", got.Span.TraceID, traceID)
	}
	if got.Span.SpanID != spanID {
		t.Errorf("SpanID = %q, want %q", got.Span.SpanID, spanID)
	}
}

func TestHexIDsToBase64_LeavesBase64AndOtherFieldsAlone(t *testing.T) {
	// Length is what distinguishes the encodings. A base64 trace id is 24
	// characters and must pass through untouched, or a compliant protojson
	// client would be corrupted by the fix meant to help the other one.
	body := []byte(`{"traceId":"CvdlGRbNQ92ESOshHIAxnA==","spanId":"t61rcWkgMzE=","other":"deadbeef"}`)
	if got := string(hexIDsToBase64(body)); got != string(body) {
		t.Errorf("base64 ids were rewritten:\n got %s\nwant %s", got, body)
	}
}

func TestEnrich_ReportsRateCardStalenessToTheGauge(t *testing.T) {
	// A registered gauge that is never set reads zero forever, and an operator
	// watching for a stuck rate card sees a permanently fresh one.
	metrics := observability.NewMetrics()
	svc := New(fakeResolver{price: testPrice(), age: 90 * time.Second},
		&fakeStore{}, testConfig(), quietLogger(), metrics)

	if _, err := svc.Enrich(context.Background(), testSpan()); err != nil {
		t.Fatalf("Enrich: %v", err)
	}

	got := testutil.ToFloat64(metrics.PriceCacheAge)
	if got != 90 {
		t.Fatalf("rate_card_age_seconds = %v, want 90", got)
	}
}
