package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/cost"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// insertSpans names every column explicitly.
//
// "INSERT INTO spans" without a column list binds by table order, so adding a
// column to the schema silently shifts every value one place to the right and
// starts writing token counts into cost columns. The list is verbose; the
// alternative is a corruption that passes every test that does not read back.
const insertSpans = `INSERT INTO spans (
	tenant_id, occurred_at,
	trace_id, span_id, parent_span_id, name,
	provider, operation, request_model, response_model, region, streaming, status, duration_ms,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, usage_source,
	cost_input_nanos, cost_output_nanos, cost_cache_read_nanos, cost_cache_write_nanos,
	cost_total_nanos, cost_confidence, price_id, price_source, unpriced_classes,
	agent_id, workflow_id, environment, feature, customer_id, run_id, user_id, labels,
	attributes,
	enriched_at, rate_card_age_ms, schema_version
)`

// promoted attributes already have their own column. Storing them a second
// time in the attributes map would roughly double the width of the widest
// column in the table to hold data that is already indexed.
var promoted = map[string]bool{
	span.AttrSystem: true, span.AttrOperationName: true,
	span.AttrRequestModel: true, span.AttrResponseModel: true,
	span.AttrUsageInputTokens: true, span.AttrUsageOutputTokens: true,
	span.AttrUsageCacheRead: true, span.AttrUsageCacheCreation: true,
	span.AttrUsageReasoning: true, span.AttrUsageSource: true,
	span.AttrCloudRegion: true, span.AttrAWSRegion: true, span.AttrStreaming: true,
	attribution.KeyTenantID: true, attribution.KeyAgentID: true,
	attribution.KeyWorkflowID: true, attribution.KeyRunID: true,
	attribution.KeyCustomerID: true, attribution.KeyEnvironment: true,
	attribution.KeyFeature: true, attribution.KeyUserID: true,
}

// WriteRecords inserts a batch of enriched spans.
//
// Batched, always. ClickHouse creates a part per insert and merges them in the
// background; a thousand single-row inserts a second produces a thousand parts
// a second and the merge scheduler never catches up. The caller is responsible
// for batching — this method is not a place to buffer.
func (c *Client) WriteRecords(ctx context.Context, records []cost.Record) error {
	if len(records) == 0 {
		return nil
	}
	start := time.Now()

	batch, err := c.conn.PrepareBatch(ctx, insertSpans)
	if err != nil {
		c.observeWrite("error", start, len(records))
		return fmt.Errorf("clickhouse: prepare batch: %w", err)
	}

	// Indexed: a record is over half a kilobyte and this loop runs once per
	// span on the write path.
	for i := range records {
		if err := appendRecord(batch, &records[i]); err != nil {
			_ = batch.Abort()
			c.observeWrite("error", start, len(records))
			return err
		}
	}

	if err := batch.Send(); err != nil {
		c.observeWrite("error", start, len(records))
		return fmt.Errorf("clickhouse: send batch of %d: %w", len(records), err)
	}

	c.observeWrite("ok", start, len(records))
	return nil
}

type batchAppender interface {
	Append(v ...any) error
}

func appendRecord(batch batchAppender, r *cost.Record) error {
	s := r.Span
	b := r.Attribution

	attrs := make(map[string]string, len(s.Attributes))
	for k, v := range s.Attributes {
		if promoted[k] || strings.HasPrefix(k, attribution.LabelPrefix) {
			continue
		}
		attrs[k] = v
	}

	unpriced := make([]string, 0, len(r.Cost.UnpricedClasses))
	for _, cl := range r.Cost.UnpricedClasses {
		unpriced = append(unpriced, string(cl))
	}

	labels := b.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	err := batch.Append(
		b.TenantID, s.StartTime.UTC(),
		s.TraceID, s.SpanID, s.ParentID, s.Name,
		string(s.Provider), string(s.Operation), s.RequestModel, s.ResponseModel, s.Region,
		boolToUint8(s.Streaming), string(s.Status), uint32(s.Duration().Milliseconds()),
		uint64(s.Usage.InputTokens), uint64(s.Usage.OutputTokens),
		uint64(s.Usage.CacheReadTokens), uint64(s.Usage.CacheWriteTokens),
		uint64(s.Usage.ReasoningTokens), string(s.Usage.Source),
		int64(r.Cost.ByClass[pricing.ClassInput]), int64(r.Cost.ByClass[pricing.ClassOutput]),
		int64(r.Cost.ByClass[pricing.ClassCacheRead]), int64(r.Cost.ByClass[pricing.ClassCacheWrite]),
		int64(r.Cost.Total), string(r.Cost.Confidence), r.Cost.PriceID, r.Cost.PriceSource, unpriced,
		b.AgentID, b.WorkflowID, b.Environment, b.Feature, b.CustomerID, b.RunID, b.UserID, labels,
		attrs,
		r.EnrichedAt.UTC(), uint32(r.RateCardAge.Milliseconds()), uint16(r.SchemaVersion),
	)
	if err != nil {
		return fmt.Errorf("clickhouse: append record %s: %w", r.ID(), err)
	}
	return nil
}

func (c *Client) observeWrite(outcome string, start time.Time, rows int) {
	if c.metrics == nil {
		return
	}
	c.metrics.WriteDuration.WithLabelValues(outcome).Observe(time.Since(start).Seconds())
	if outcome == "ok" {
		c.metrics.WriteBatchSize.Observe(float64(rows))
	}
}

func boolToUint8(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}
