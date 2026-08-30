package query

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Dimension is a column a result may be grouped by.
//
// A closed set, not a free string. Every value here is interpolated into SQL
// as a column name — parameters cannot bind identifiers — so the allowlist is
// the injection boundary, and it is the reason this type exists at all.
type Dimension string

const (
	DimProvider    Dimension = "provider"
	DimModel       Dimension = "model"
	DimOperation   Dimension = "operation"
	DimAgent       Dimension = "agent"
	DimWorkflow    Dimension = "workflow"
	DimCustomer    Dimension = "customer"
	DimEnvironment Dimension = "environment"
	DimConfidence  Dimension = "confidence"
)

// column maps a dimension to its physical column. Both tables use the same
// names, so one map serves the raw table and the rollup.
var column = map[Dimension]string{
	DimProvider:    "provider",
	DimModel:       "response_model",
	DimOperation:   "operation",
	DimAgent:       "agent_id",
	DimWorkflow:    "workflow_id",
	DimCustomer:    "customer_id",
	DimEnvironment: "environment",
	DimConfidence:  "cost_confidence",
}

// Column returns the physical column for a dimension. The second return is
// false for anything not on the allowlist; callers must not proceed without it.
func (d Dimension) Column() (string, bool) {
	c, ok := column[d]
	return c, ok
}

// ParseDimension validates a caller-supplied group-by value.
func ParseDimension(s string) (Dimension, error) {
	d := Dimension(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := column[d]; !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownDimension, s)
	}
	return d, nil
}

// Granularity is a time bucket size.
type Granularity string

const (
	GranularityHour  Granularity = "hour"
	GranularityDay   Granularity = "day"
	GranularityMonth Granularity = "month"
)

// bucketFunc is the ClickHouse function for each granularity. Same reasoning
// as Dimension: this string reaches SQL, so it comes from a map, never from a
// request.
var bucketFunc = map[Granularity]string{
	GranularityHour:  "toStartOfHour",
	GranularityDay:   "toStartOfDay",
	GranularityMonth: "toStartOfMonth",
}

// BucketFunc returns the ClickHouse function for this granularity, and
// false for a value that is not on the allowlist.
func (g Granularity) BucketFunc() (string, bool) {
	f, ok := bucketFunc[g]
	return f, ok
}

// ParseGranularity validates a caller-supplied bucket size. An empty value
// means the default rather than an error.
func ParseGranularity(s string) (Granularity, error) {
	if strings.TrimSpace(s) == "" {
		return GranularityDay, nil
	}
	g := Granularity(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := bucketFunc[g]; !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownGranularity, s)
	}
	return g, nil
}

// Filters narrows a query. Every field is an OR within itself and an AND
// across fields, which is the only combination anyone has ever wanted from a
// cost dashboard.
type Filters struct {
	Providers    []string
	Models       []string
	Operations   []string
	Agents       []string
	Workflows    []string
	Customers    []string
	Environments []string
	Confidences  []string
}

// Empty reports whether any filter is set.
func (f Filters) Empty() bool {
	return len(f.Providers) == 0 && len(f.Models) == 0 && len(f.Operations) == 0 &&
		len(f.Agents) == 0 && len(f.Workflows) == 0 && len(f.Customers) == 0 &&
		len(f.Environments) == 0 && len(f.Confidences) == 0
}

// Query is a validated read request.
//
// TenantID is not settable from a request body anywhere in this system; the
// service copies it from the authenticated principal. It lives on the struct
// so that no query can be built without one.
type Query struct {
	TenantID    string
	From        time.Time
	To          time.Time
	Granularity Granularity
	GroupBy     []Dimension
	Filters     Filters
	Limit       int

	// ForceRawSpans bypasses the pre-aggregated rollup and reads the span
	// table directly. Slower by orders of magnitude, and exposed on purpose:
	// it is how a disputed dashboard number gets checked against the rows it
	// claims to summarise, and how the integration suite proves the rollup and
	// the raw table still agree.
	ForceRawSpans bool
}

// Limits. A dashboard that can ask for two years of hourly buckets across
// every customer will get them, once, and then the cluster will be busy for
// the rest of the afternoon.
const (
	MaxRange     = 400 * 24 * time.Hour
	MaxGroupBy   = 4
	MaxLimit     = 1000
	DefaultLimit = 100
)

// Sentinel errors owned by this package. Every one of them is a caller
// mistake, and the handler maps them to 400 rather than 500.
var (
	ErrNoTenant           = errors.New("query: tenant is required")
	ErrBadRange           = errors.New("query: 'to' must be after 'from'")
	ErrRangeTooLarge      = errors.New("query: time range exceeds the maximum")
	ErrUnknownDimension   = errors.New("query: unknown group-by dimension")
	ErrUnknownGranularity = errors.New("query: unknown granularity")
	ErrTooManyDimensions  = errors.New("query: too many group-by dimensions")
)

// Normalise applies defaults and rejects anything unsafe or unbounded. It runs
// before any SQL is built, and the query builder assumes it has run.
func (q *Query) Normalise() error {
	if strings.TrimSpace(q.TenantID) == "" {
		return ErrNoTenant
	}
	if q.To.IsZero() {
		q.To = time.Now().UTC()
	}
	if q.From.IsZero() {
		q.From = q.To.Add(-7 * 24 * time.Hour)
	}
	q.From = q.From.UTC()
	q.To = q.To.UTC()

	if !q.To.After(q.From) {
		return ErrBadRange
	}
	if q.To.Sub(q.From) > MaxRange {
		return fmt.Errorf("%w: %s requested, %s allowed",
			ErrRangeTooLarge, q.To.Sub(q.From), MaxRange)
	}

	if q.Granularity == "" {
		q.Granularity = GranularityDay
	}
	if _, ok := q.Granularity.BucketFunc(); !ok {
		return fmt.Errorf("%w: %q", ErrUnknownGranularity, q.Granularity)
	}

	if len(q.GroupBy) > MaxGroupBy {
		return fmt.Errorf("%w: %d requested, %d allowed", ErrTooManyDimensions, len(q.GroupBy), MaxGroupBy)
	}
	for _, d := range q.GroupBy {
		if _, ok := d.Column(); !ok {
			return fmt.Errorf("%w: %q", ErrUnknownDimension, d)
		}
	}

	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	if q.Limit > MaxLimit {
		q.Limit = MaxLimit
	}
	return nil
}

// NeedsRawSpans reports whether this query must read the raw span table
// instead of the hourly rollup.
//
// The rollup is pre-aggregated on a fixed key. Anything grouped or filtered by
// a column that is not in that key — or bucketed finer than an hour — cannot
// be answered from it, and answering it from the rollup anyway would return a
// number that is quietly wrong rather than an error.
func (q Query) NeedsRawSpans() bool {
	if q.ForceRawSpans {
		return true
	}
	if q.Granularity == "" {
		return true
	}
	if _, ok := bucketFunc[q.Granularity]; !ok {
		return true
	}
	// Every dimension currently supported is present in the rollup key, so
	// only sub-hour granularity forces the raw table today. The check stays
	// explicit because the next dimension added will not be.
	for _, d := range q.GroupBy {
		if !rollupHasDimension(d) {
			return true
		}
	}
	return false
}

func rollupHasDimension(d Dimension) bool {
	switch d {
	case DimProvider, DimModel, DimOperation, DimAgent, DimWorkflow, DimCustomer,
		DimEnvironment, DimConfidence:
		return true
	default:
		return false
	}
}
