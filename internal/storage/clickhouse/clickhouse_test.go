//go:build integration

// Real ClickHouse, via Testcontainers.
//
// A mocked database proves nothing here. The value of this package is entirely
// in its SQL — the column list matching the schema, LowCardinality behaving,
// the materialised view actually populating — and none of that is exercised by
// a fake that returns whatever the test asked for.
package clickhouse

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	chmodule "github.com/testcontainers/testcontainers-go/modules/clickhouse"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/cost"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/query"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
	"github.com/harish-labs-2103/AI-Costing/migrations"
)

const (
	testDatabase = "aicost"
	testUsername = "default"
	testPassword = "clickhouse"
)

func startClickHouse(t *testing.T) *Client {
	t.Helper()
	ctx := context.Background()

	// A real password, not an empty one. With CLICKHOUSE_PASSWORD="" the
	// entrypoint's user setup and the HTTP port becoming reachable race each
	// other, and a connection that lands in between is rejected with
	// "authentication failed" — intermittently, which is worse than always.
	container, err := chmodule.Run(ctx, "clickhouse/clickhouse-server:24.8-alpine",
		chmodule.WithDatabase(testDatabase),
		chmodule.WithUsername(testUsername),
		chmodule.WithPassword(testPassword),
		// The module waits on the HTTP port; we connect on the native one.
		testcontainers.WithWaitStrategy(wait.ForAll(
			wait.ForHTTP("/").WithPort("8123/tcp"),
			wait.ForListeningPort("9000/tcp"),
		).WithStartupTimeoutDefault(90*time.Second)),
	)
	if err != nil {
		t.Fatalf("start clickhouse: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })

	host, err := container.ConnectionHost(ctx)
	if err != nil {
		t.Fatalf("connection host: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client, err := New(ctx, config.ClickHouse{
		Addrs:        []string{host},
		Database:     testDatabase,
		Username:     testUsername,
		Password:     testPassword,
		DialTimeout:  config.Duration(10 * time.Second),
		MaxOpenConns: 4,
	}, log, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if _, err := Migrate(ctx, client, migrations.Up); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return client
}

func record(t *testing.T, at time.Time, model, agent string, nanos int64, confidence cost.Confidence) cost.Record {
	t.Helper()
	s := span.Span{
		TraceID:   "0af7651916cd43dd8448eb211c80319c",
		SpanID:    "b7ad6b71" + at.Format("05.000000"),
		Name:      "chat " + model,
		StartTime: at,
		EndTime:   at.Add(900 * time.Millisecond),
		Status:    span.StatusOK,
	}
	s.ApplyAttributes(map[string]string{
		span.AttrSystem:            "openai",
		span.AttrOperationName:     "chat",
		span.AttrRequestModel:      model,
		span.AttrResponseModel:     model,
		span.AttrUsageInputTokens:  "1000",
		span.AttrUsageOutputTokens: "500",
		attribution.KeyTenantID:    "acme",
		attribution.KeyAgentID:     agent,
		attribution.KeyCustomerID:  "cust-1",
		attribution.KeyEnvironment: "production",
		"http.request.method":      "POST", // an unpromoted attribute
	})

	return cost.Record{
		Span:        s,
		Attribution: attribution.FromSpan(s),
		Cost: cost.Cost{
			Total: cost.Amount(nanos),
			ByClass: map[pricing.TokenClass]cost.Amount{
				pricing.ClassInput:  cost.Amount(nanos / 2),
				pricing.ClassOutput: cost.Amount(nanos - nanos/2),
			},
			Currency:   "USD",
			Confidence: confidence,
			PriceID:    "p-test",
		},
		EnrichedAt:    at.Add(time.Second),
		SchemaVersion: cost.SchemaVersion,
	}
}

func TestWriteAndAggregate(t *testing.T) {
	client := startClickHouse(t)
	ctx := context.Background()

	base := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	records := []cost.Record{
		record(t, base, "gpt-4o", "research", 10_000_000, cost.ConfidenceExact),
		record(t, base.Add(time.Minute), "gpt-4o", "research", 5_000_000, cost.ConfidenceExact),
		record(t, base.Add(2*time.Minute), "gpt-4o-mini", "summarise", 1_000_000, cost.ConfidenceExact),
		record(t, base.Add(3*time.Minute), "gpt-4o", "research", 0, cost.ConfidenceUnknown),
	}
	if err := client.WriteRecords(ctx, records); err != nil {
		t.Fatalf("WriteRecords: %v", err)
	}

	q := query.Query{
		TenantID:    "acme",
		From:        base.Add(-time.Hour),
		To:          time.Now().UTC().Add(time.Hour),
		Granularity: query.GranularityHour,
	}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}

	sum, err := client.Summary(ctx, q)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if sum.Spans != 4 {
		t.Errorf("spans = %d, want 4", sum.Spans)
	}
	if sum.CostNanos != 16_000_000 {
		t.Errorf("cost = %d nanos, want 16000000", sum.CostNanos)
	}
	if sum.UnknownSpans != 1 {
		t.Errorf("unknown_spans = %d, want 1; an unpriceable span must stay visible", sum.UnknownSpans)
	}

	byModel := q
	byModel.GroupBy = []query.Dimension{query.DimModel}
	groups, err := client.Breakdown(ctx, byModel)
	if err != nil {
		t.Fatalf("Breakdown: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	if groups[0].Key[query.DimModel] != "gpt-4o" {
		t.Errorf("first group = %v, want gpt-4o (most expensive first)", groups[0].Key)
	}
	if groups[0].CostNanos != 15_000_000 {
		t.Errorf("gpt-4o cost = %d, want 15000000", groups[0].CostNanos)
	}

	buckets, err := client.Timeseries(ctx, q)
	if err != nil {
		t.Fatalf("Timeseries: %v", err)
	}
	if len(buckets) == 0 {
		t.Fatal("no buckets returned")
	}
}

func TestTenantIsolation(t *testing.T) {
	// The isolation boundary, proven against real SQL rather than asserted in
	// a comment.
	client := startClickHouse(t)
	ctx := context.Background()

	at := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	acme := record(t, at, "gpt-4o", "research", 10_000_000, cost.ConfidenceExact)

	globex := record(t, at.Add(time.Minute), "gpt-4o", "research", 99_000_000, cost.ConfidenceExact)
	globex.Attribution.TenantID = "globex"

	if err := client.WriteRecords(ctx, []cost.Record{acme, globex}); err != nil {
		t.Fatalf("WriteRecords: %v", err)
	}

	q := query.Query{TenantID: "acme", From: at.Add(-time.Hour), To: time.Now().UTC().Add(time.Hour)}
	if err := q.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}

	sum, err := client.Summary(ctx, q)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if sum.CostNanos != 10_000_000 {
		t.Fatalf("cost = %d, want only acme's 10000000", sum.CostNanos)
	}
}

func TestHourlyRollupMatchesTheRawTable(t *testing.T) {
	// The rollup is the read path for most dashboard queries. If it ever
	// disagrees with the raw table, every number the customer sees is wrong
	// and nothing in the application would notice.
	client := startClickHouse(t)
	ctx := context.Background()

	at := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	var records []cost.Record
	for i := 0; i < 20; i++ {
		records = append(records, record(t, at.Add(time.Duration(i)*time.Minute),
			"gpt-4o", "research", int64(1_000_000*(i+1)), cost.ConfidenceExact))
	}
	if err := client.WriteRecords(ctx, records); err != nil {
		t.Fatalf("WriteRecords: %v", err)
	}

	base := query.Query{
		TenantID: "acme", From: at.Add(-time.Hour), To: time.Now().UTC().Add(time.Hour),
		Granularity: query.GranularityHour,
	}
	if err := base.Normalise(); err != nil {
		t.Fatalf("Normalise: %v", err)
	}

	fromRollup, err := client.Summary(ctx, base)
	if err != nil {
		t.Fatalf("rollup summary: %v", err)
	}

	raw := base
	raw.ForceRawSpans = true
	rawSum, err := client.Summary(ctx, raw)
	if err != nil {
		t.Fatalf("raw summary: %v", err)
	}

	if fromRollup.CostNanos != rawSum.CostNanos || fromRollup.Spans != rawSum.Spans {
		t.Fatalf("rollup %+v disagrees with raw %+v", fromRollup.Totals, rawSum.Totals)
	}
}
