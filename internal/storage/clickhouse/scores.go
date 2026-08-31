package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/score"
)

const insertScores = `INSERT INTO scores (
	tenant_id, observed_at, trace_id, span_id, name, kind, value, category, source, comment
)`

// WriteScores stores a batch of quality scores.
func (c *Client) WriteScores(ctx context.Context, scores []score.Score) error {
	if len(scores) == 0 {
		return nil
	}
	start := time.Now()

	batch, err := c.conn.PrepareBatch(ctx, insertScores)
	if err != nil {
		c.observeWrite("error", start, len(scores))
		return fmt.Errorf("clickhouse: prepare score batch: %w", err)
	}

	for i := range scores {
		s := &scores[i]
		if err := batch.Append(
			s.TenantID, s.ObservedAt.UTC(), s.TraceID, s.SpanID,
			s.Name, string(s.Kind), s.Value, s.Category, string(s.Source), s.Comment,
		); err != nil {
			_ = batch.Abort()
			c.observeWrite("error", start, len(scores))
			return fmt.Errorf("clickhouse: append score %s: %w", s.ID(), err)
		}
	}

	if err := batch.Send(); err != nil {
		c.observeWrite("error", start, len(scores))
		return fmt.Errorf("clickhouse: send %d scores: %w", len(scores), err)
	}

	c.observeWrite("ok", start, len(scores))
	return nil
}

// Quality answers "what did quality cost" for a grouping.
//
// This is the one query in the system that joins. Cost lives on the span and
// the verdict lives on a row written minutes or hours later, so there is no
// pre-aggregate that could hold both — a rollup would have to be rewritten
// every time a score landed.
//
// The join is bounded hard on both sides by tenant and time range, and the
// scores side is filtered to one name, so the right-hand table ClickHouse
// holds in memory is a slice of one metric over one window rather than every
// score ever recorded.
//
// FINAL on the scores side because the table is a ReplacingMergeTree: without
// it, a re-run judge's old verdict is still on disk until the parts merge and
// would be averaged in alongside its correction.
func (c *Client) Quality(ctx context.Context, q score.Query) ([]score.Group, error) {
	col, ok := q.Dimension.Column()
	if !ok {
		return nil, fmt.Errorf("clickhouse: %w: %q", score.ErrBadDimension, q.Dimension)
	}

	sql := fmt.Sprintf(`
		SELECT
			s.%s AS dimension,
			count()                                  AS scored_spans,
			avg(sc.value)                            AS mean_score,
			min(sc.value)                            AS min_score,
			max(sc.value)                            AS max_score,
			sum(s.cost_total_nanos)                  AS cost_nanos,
			sum(s.input_tokens)                      AS input_tokens,
			sum(s.output_tokens)                     AS output_tokens
		FROM spans AS s
		INNER JOIN (
			SELECT tenant_id, trace_id, span_id, value
			FROM scores FINAL
			WHERE tenant_id = ? AND name = ?
			  AND observed_at >= ? AND observed_at < ?
		) AS sc
		  ON s.tenant_id = sc.tenant_id AND s.trace_id = sc.trace_id AND s.span_id = sc.span_id
		WHERE s.tenant_id = ? AND s.occurred_at >= ? AND s.occurred_at < ?
		GROUP BY dimension
		ORDER BY cost_nanos DESC
		LIMIT %d`, col, q.Limit)

	// Scores may land well after the span, so the scores window is widened
	// past the span window. Using the same bounds would drop the verdict on
	// every call near the end of the range — exactly the most recent data,
	// which is what anyone looking at a dashboard is looking at.
	scoreFrom := q.From
	scoreTo := q.To.Add(score.MaxScoreLag)

	rows, err := c.conn.Query(ctx, sql,
		q.TenantID, q.Name, scoreFrom, scoreTo,
		q.TenantID, q.From, q.To)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: quality: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []score.Group
	for rows.Next() {
		var g score.Group
		if err := rows.Scan(&g.Key, &g.ScoredSpans, &g.MeanScore, &g.MinScore, &g.MaxScore,
			&g.CostNanos, &g.InputTokens, &g.OutputTokens); err != nil {
			return nil, fmt.Errorf("clickhouse: scan quality row: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ScoreNames lists the score names a tenant has recorded, so a UI can offer
// them without the caller having to know what their own judges emit.
func (c *Client) ScoreNames(ctx context.Context, tenantID string, from, to time.Time) ([]score.NameInfo, error) {
	// any(kind) rather than a group on it: a name is recorded with one kind in
	// practice, and grouping on both would list the same score twice if a
	// client ever sent it inconsistently.
	rows, err := c.conn.Query(ctx, `
		SELECT name, any(kind) AS kind FROM scores
		WHERE tenant_id = ? AND observed_at >= ? AND observed_at < ?
		GROUP BY name
		ORDER BY name`, tenantID, from, to)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: score names: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []score.NameInfo
	for rows.Next() {
		var (
			name string
			kind string
		)
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, fmt.Errorf("clickhouse: scan score name: %w", err)
		}
		out = append(out, score.NameInfo{Name: name, Kind: score.Kind(kind)})
	}
	return out, rows.Err()
}
