package score

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// MaxScoreLag is how long after a call a score may still arrive and still be
// counted against it.
//
// The read path widens its scores window by this much past the span window.
// Without it, every call near the end of a range loses its verdict — which is
// the most recent data, and the part of the dashboard anyone is actually
// looking at.
const MaxScoreLag = 7 * 24 * time.Hour

// Store is the score store as this package needs it.
type Store interface {
	WriteScores(ctx context.Context, scores []Score) error
	Quality(ctx context.Context, q Query) ([]Group, error)
	ScoreNames(ctx context.Context, tenantID string, from, to time.Time) ([]NameInfo, error)
}

// NameInfo is a score name and how it should be read.
//
// The kind travels with the name because a caller choosing which score to
// chart has to know whether averaging it is meaningful before it asks.
type NameInfo struct {
	Name string
	Kind Kind
}

// Averageable reports whether this score can be summarised as a mean.
func (n NameInfo) Averageable() bool { return n.Kind.Averageable() }

// Dimension is a span column a quality result may be grouped by.
//
// A closed set, like the cost query's. The value is interpolated into SQL as a
// column name, so the allowlist is the injection boundary.
type Dimension string

const (
	DimModel       Dimension = "model"
	DimProvider    Dimension = "provider"
	DimAgent       Dimension = "agent"
	DimWorkflow    Dimension = "workflow"
	DimCustomer    Dimension = "customer"
	DimEnvironment Dimension = "environment"
)

var dimColumn = map[Dimension]string{
	DimModel:       "response_model",
	DimProvider:    "provider",
	DimAgent:       "agent_id",
	DimWorkflow:    "workflow_id",
	DimCustomer:    "customer_id",
	DimEnvironment: "environment",
}

// Column returns the physical column, and false for anything not allowlisted.
func (d Dimension) Column() (string, bool) {
	c, ok := dimColumn[d]
	return c, ok
}

// ParseDimension validates a caller-supplied group-by value.
func ParseDimension(s string) (Dimension, error) {
	d := Dimension(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := dimColumn[d]; !ok {
		return "", fmt.Errorf("%w: %q", ErrBadDimension, s)
	}
	return d, nil
}

// Sentinel errors owned by the read side of this package.
var (
	ErrBadDimension  = errors.New("score: unknown group-by dimension")
	ErrBadRange      = errors.New("score: 'to' must be after 'from'")
	ErrRangeTooLarge = errors.New("score: time range exceeds the maximum")
)

// Query limits and defaults.
const (
	MaxRange     = 400 * 24 * time.Hour
	MaxLimit     = 1000
	DefaultLimit = 100
)

// Query is a validated quality read.
type Query struct {
	TenantID  string
	Name      string
	From      time.Time
	To        time.Time
	Dimension Dimension
	Limit     int
}

// Normalise applies defaults and rejects anything unsafe. The SQL builder
// assumes it has run.
func (q *Query) Normalise() error {
	if strings.TrimSpace(q.TenantID) == "" {
		return ErrNoTenant
	}
	if strings.TrimSpace(q.Name) == "" {
		return ErrNoName
	}
	if q.To.IsZero() {
		q.To = time.Now().UTC()
	}
	if q.From.IsZero() {
		q.From = q.To.Add(-7 * 24 * time.Hour)
	}
	q.From, q.To = q.From.UTC(), q.To.UTC()

	if !q.To.After(q.From) {
		return ErrBadRange
	}
	if q.To.Sub(q.From) > MaxRange {
		return fmt.Errorf("%w: %s requested, %s allowed", ErrRangeTooLarge, q.To.Sub(q.From), MaxRange)
	}

	if q.Dimension == "" {
		q.Dimension = DimModel
	}
	if _, ok := q.Dimension.Column(); !ok {
		return fmt.Errorf("%w: %q", ErrBadDimension, q.Dimension)
	}

	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	if q.Limit > MaxLimit {
		q.Limit = MaxLimit
	}
	return nil
}

// Group is one row of a quality breakdown.
type Group struct {
	Key          string
	ScoredSpans  uint64
	MeanScore    float64
	MinScore     float64
	MaxScore     float64
	CostNanos    int64
	InputTokens  uint64
	OutputTokens uint64
}

// CostPerPoint is the figure that makes a model switch a decision rather than
// a gamble: what a unit of quality costs on this model.
//
// Returns false when the mean is at or below zero. A cost divided by a zero
// score is not "infinitely expensive", it is a question the data cannot
// answer, and rendering it as a number invites someone to sort by it.
func (g Group) CostPerPoint() (int64, bool) {
	if g.MeanScore <= 0 || g.ScoredSpans == 0 {
		return 0, false
	}
	total := g.MeanScore * float64(g.ScoredSpans)
	if total <= 0 {
		return 0, false
	}
	return int64(float64(g.CostNanos) / total), true
}

// Service validates and applies score reads and writes.
type Service struct {
	store Store
	log   *slog.Logger
	now   func() time.Time
}

// NewService builds the quality service.
func NewService(store Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: store, log: log, now: time.Now}
}

// Record validates and stores a batch of scores.
//
// Partial acceptance, like span ingest: one malformed score must not cost the
// other nine hundred. The caller is told how many were refused.
func (s *Service) Record(ctx context.Context, tenantID string, scores []Score) (accepted, rejected int, err error) {
	if strings.TrimSpace(tenantID) == "" {
		return 0, 0, ErrNoTenant
	}
	if len(scores) > MaxBatch {
		return 0, 0, fmt.Errorf("%w: %d, limit %d", ErrBatchTooLarge, len(scores), MaxBatch)
	}

	now := s.now().UTC()
	valid := make([]Score, 0, len(scores))
	for i := range scores {
		sc := scores[i]
		// The tenant comes from the authenticated key, never from the payload.
		// A caller who can name the tenant a score belongs to can write into
		// another customer's quality data.
		sc.TenantID = tenantID
		sc = sc.Normalise(now)

		if err := sc.Validate(); err != nil {
			rejected++
			s.log.DebugContext(ctx, "score rejected", "error", err, "name", sc.Name)
			continue
		}
		valid = append(valid, sc)
	}

	if len(valid) > 0 {
		if err := s.store.WriteScores(ctx, valid); err != nil {
			return 0, rejected, fmt.Errorf("score: write: %w", err)
		}
	}
	return len(valid), rejected, nil
}

// Quality returns cost and quality side by side, grouped by a dimension.
func (s *Service) Quality(ctx context.Context, q Query) ([]Group, error) {
	if err := q.Normalise(); err != nil {
		return nil, err
	}
	groups, err := s.store.Quality(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("score: quality: %w", err)
	}
	return groups, nil
}

// Names lists the score names a tenant has recorded in a window, each with the
// kind it was recorded as.
func (s *Service) Names(ctx context.Context, tenantID string, from, to time.Time) ([]NameInfo, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrNoTenant
	}
	if to.IsZero() {
		to = s.now().UTC()
	}
	if from.IsZero() {
		from = to.Add(-30 * 24 * time.Hour)
	}
	return s.store.ScoreNames(ctx, tenantID, from.UTC(), to.UTC())
}
