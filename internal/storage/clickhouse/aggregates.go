package clickhouse

import (
	"context"
	"fmt"
	"strings"

	"github.com/harish-labs-2103/AI-Costing/internal/query"
)

// source is the physical table a query is answered from.
//
// The rollup and the raw table hold the same measures under different names —
// the rollup pre-summed a `spans` column, the raw table counts rows — so the
// expressions travel with the table choice rather than being re-derived in
// three query builders.
type source struct {
	table       string
	timeCol     string
	spansExpr   string
	unknownExpr string
}

var (
	rollupSource = source{
		table:       "spans_hourly",
		timeCol:     "hour",
		spansExpr:   "sum(spans)",
		unknownExpr: "sumIf(spans, cost_confidence = 'unknown')",
	}
	rawSource = source{
		table:       "spans",
		timeCol:     "occurred_at",
		spansExpr:   "count()",
		unknownExpr: "countIf(cost_confidence = 'unknown')",
	}
)

func sourceFor(q query.Query) source {
	if q.NeedsRawSpans() {
		return rawSource
	}
	return rollupSource
}

// measures is the shared SELECT tail. Order is fixed and matched by scanTotals;
// the two must be edited together.
func (s source) measures() string {
	return s.spansExpr + `,
		sum(input_tokens), sum(output_tokens),
		sum(cache_read_tokens), sum(cache_write_tokens),
		sum(cost_total_nanos),
		` + s.unknownExpr
}

func scanTotals(dst *query.Totals) []any {
	return []any{
		&dst.Spans, &dst.InputTokens, &dst.OutputTokens,
		&dst.CacheReadTokens, &dst.CacheWriteTokens,
		&dst.CostNanos, &dst.UnknownSpans,
	}
}

// where builds the filter clause and its arguments.
//
// Only tenant_id and the time range are unconditional, and tenant_id is first
// in every clause because it is also first in the table's ORDER BY — the
// primary key prefix is what makes any of these queries fast, and what makes
// cross-tenant reads impossible by construction.
//
// Every caller-supplied value is bound as a parameter. has(?, col) rather than
// col IN (?) because ClickHouse binds a slice as an array literal, and has()
// takes an array without ambiguity.
func where(s source, q query.Query) (clause string, args []any) {
	var b strings.Builder
	args = []any{q.TenantID, q.From, q.To}

	b.WriteString("tenant_id = ? AND ")
	b.WriteString(s.timeCol)
	b.WriteString(" >= ? AND ")
	b.WriteString(s.timeCol)
	b.WriteString(" < ?")

	add := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		b.WriteString(" AND has(?, ")
		b.WriteString(col)
		b.WriteString(")")
		args = append(args, vals)
	}

	f := q.Filters
	add("provider", f.Providers)
	add("response_model", f.Models)
	add("operation", f.Operations)
	add("agent_id", f.Agents)
	add("workflow_id", f.Workflows)
	add("customer_id", f.Customers)
	add("environment", f.Environments)
	add("cost_confidence", f.Confidences)

	return b.String(), args
}

// Timeseries returns cost bucketed over time.
func (c *Client) Timeseries(ctx context.Context, q query.Query) ([]query.Bucket, error) {
	src := sourceFor(q)
	bucketFn, ok := q.Granularity.BucketFunc()
	if !ok {
		// Unreachable after Normalise; the guard stays because this string is
		// interpolated into SQL and the cost of being wrong is not a bug report.
		return nil, fmt.Errorf("clickhouse: %w: %q", query.ErrUnknownGranularity, q.Granularity)
	}

	clause, args := where(src, q)
	sql := fmt.Sprintf(`
		SELECT %s(%s) AS bucket, %s
		FROM %s
		WHERE %s
		GROUP BY bucket
		ORDER BY bucket`,
		bucketFn, src.timeCol, src.measures(), src.table, clause)

	rows, err := c.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: timeseries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []query.Bucket
	for rows.Next() {
		var bucket query.Bucket
		dst := append([]any{&bucket.Start}, scanTotals(&bucket.Totals)...)
		if err := rows.Scan(dst...); err != nil {
			return nil, fmt.Errorf("clickhouse: scan timeseries row: %w", err)
		}
		out = append(out, bucket)
	}
	return out, rows.Err()
}

// Breakdown returns cost grouped by dimensions, most expensive first.
func (c *Client) Breakdown(ctx context.Context, q query.Query) ([]query.Group, error) {
	src := sourceFor(q)

	cols := make([]string, 0, len(q.GroupBy))
	for _, d := range q.GroupBy {
		col, ok := d.Column()
		if !ok {
			return nil, fmt.Errorf("clickhouse: %w: %q", query.ErrUnknownDimension, d)
		}
		cols = append(cols, col)
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("clickhouse: %w: breakdown needs a dimension", query.ErrUnknownDimension)
	}

	clause, args := where(src, q)
	grouped := strings.Join(cols, ", ")
	sql := fmt.Sprintf(`
		SELECT %s, %s
		FROM %s
		WHERE %s
		GROUP BY %s
		ORDER BY sum(cost_total_nanos) DESC
		LIMIT %d`,
		grouped, src.measures(), src.table, clause, grouped, q.Limit)

	rows, err := c.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: breakdown: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []query.Group
	for rows.Next() {
		keys := make([]string, len(q.GroupBy))
		dst := make([]any, 0, len(keys)+7)
		for i := range keys {
			dst = append(dst, &keys[i])
		}
		var totals query.Totals
		dst = append(dst, scanTotals(&totals)...)

		if err := rows.Scan(dst...); err != nil {
			return nil, fmt.Errorf("clickhouse: scan breakdown row: %w", err)
		}

		g := query.Group{Key: make(map[query.Dimension]string, len(keys)), Totals: totals}
		for i, d := range q.GroupBy {
			g.Key[d] = keys[i]
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Summary returns the totals for a range.
func (c *Client) Summary(ctx context.Context, q query.Query) (query.Summary, error) {
	src := sourceFor(q)
	clause, args := where(src, q)

	sql := fmt.Sprintf(`SELECT %s FROM %s WHERE %s`, src.measures(), src.table, clause)

	var s query.Summary
	row := c.conn.QueryRow(ctx, sql, args...)
	if err := row.Scan(scanTotals(&s.Totals)...); err != nil {
		return query.Summary{}, fmt.Errorf("clickhouse: summary: %w", err)
	}
	return s, nil
}

// compile-time proof that the client satisfies the read contract the query
// service declared. Without this, a signature drift is only discovered by
// whichever main.go wires them together.
var _ query.Reader = (*Client)(nil)
