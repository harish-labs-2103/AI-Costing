// Package query is the read side. Aggregates only.
//
// There is no "fetch me these spans" method here on purpose. Customers ask
// "where is my money going", and every such question is an aggregate. Exposing
// row-level reads would put an unbounded scan one careless parameter away, and
// would tempt the dashboard into doing arithmetic that belongs in SQL.
package query

import (
	"context"
	"fmt"
	"time"
)

// Bucket is one time bucket of a series.
type Bucket struct {
	Start time.Time
	Totals
}

// Group is one row of a breakdown, keyed by the grouped dimensions.
type Group struct {
	Key map[Dimension]string
	Totals
}

// Totals are the measures every result carries.
//
// Cost is in nanodollars, as an integer, all the way to the JSON boundary.
// Converting to a float here would reintroduce, at the last possible moment,
// exactly the drift the storage layer went to some trouble to avoid.
type Totals struct {
	Spans            uint64
	InputTokens      uint64
	OutputTokens     uint64
	CacheReadTokens  uint64
	CacheWriteTokens uint64
	CostNanos        int64

	// UnknownSpans is the count that could not be priced. It is reported
	// beside every total rather than folded into it, because a total that
	// hides its own incompleteness is the thing that loses a customer's trust
	// the first time it disagrees with their invoice.
	UnknownSpans uint64
}

// Summary is the headline for a range.
type Summary struct {
	Totals
	From time.Time
	To   time.Time
}

// Reader is the storage-facing contract.
//
// Declared here with the consumer and implemented in
// internal/storage/clickhouse. Three methods, all aggregates, all
// tenant-scoped by construction: a Reader implementation is handed a Query
// that already carries the authenticated tenant, and has no way to be asked
// for anything wider.
type Reader interface {
	Timeseries(ctx context.Context, q Query) ([]Bucket, error)
	Breakdown(ctx context.Context, q Query) ([]Group, error)
	Summary(ctx context.Context, q Query) (Summary, error)
}

// Service validates queries and applies read policy.
//
// The validation is not a formality: Normalise is what turns a request into
// something the SQL builder is allowed to interpolate, and every method here
// runs it before touching the Reader.
type Service struct {
	reader Reader
}

// NewService wraps a Reader with query validation and read policy.
func NewService(r Reader) *Service { return &Service{reader: r} }

// Timeseries returns cost bucketed over time.
func (s *Service) Timeseries(ctx context.Context, q Query) ([]Bucket, error) {
	if err := q.Normalise(); err != nil {
		return nil, err
	}
	buckets, err := s.reader.Timeseries(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query: timeseries: %w", err)
	}
	return buckets, nil
}

// Breakdown returns cost grouped by one or more dimensions, largest first.
func (s *Service) Breakdown(ctx context.Context, q Query) ([]Group, error) {
	if err := q.Normalise(); err != nil {
		return nil, err
	}
	if len(q.GroupBy) == 0 {
		return nil, fmt.Errorf("%w: a breakdown needs at least one dimension", ErrUnknownDimension)
	}
	groups, err := s.reader.Breakdown(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query: breakdown: %w", err)
	}
	return groups, nil
}

// Summary returns the totals for a range.
func (s *Service) Summary(ctx context.Context, q Query) (Summary, error) {
	if err := q.Normalise(); err != nil {
		return Summary{}, err
	}
	sum, err := s.reader.Summary(ctx, q)
	if err != nil {
		return Summary{}, fmt.Errorf("query: summary: %w", err)
	}
	sum.From, sum.To = q.From, q.To
	return sum, nil
}
