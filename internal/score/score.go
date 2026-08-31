// Package score is the quality signal: named measurements attached to a span
// or a run after the fact.
//
// The defining constraint is that a score arrives later than the thing it
// measures. An LLM judge runs seconds after the call, a human thumbs-up
// arrives minutes later, a regression suite runs overnight. Scores therefore
// cannot be a column on the span — the analytical store does not update rows —
// and are written to their own table, joined at read time.
//
// This matters beyond storage layout. The product's eventual pitch is "move
// this workload to a cheaper model", and that recommendation is indefensible
// without a quality number beside the cost. Cost per point is the figure that
// makes a switch a decision rather than a gamble.
package score

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Kind is how a score's value should be read.
type Kind string

const (
	// KindNumeric is a bare number — a judge's 0..1, a latency budget, a BLEU
	// score. Averaged across spans.
	KindNumeric Kind = "numeric"
	// KindBoolean is pass or fail, carried as 1 or 0 so the average of a set
	// is its pass rate.
	KindBoolean Kind = "boolean"
	// KindCategorical is a label — "helpful", "refused", "hallucinated". The
	// value carries the bucket, and only counts per category are meaningful.
	KindCategorical Kind = "categorical"
)

// Averageable reports whether a mean over this kind means anything.
//
// Categorical scores do not average: the mean of "approved" and "refused" is
// not a number, and a UI that renders it as 0.0% tells the reader the model
// scored zero when in fact nothing was measured on that scale.
func (k Kind) Averageable() bool {
	return k == KindNumeric || k == KindBoolean
}

// Source records who produced the score, because the three are not equally
// trustworthy and a total that mixes them silently is not defensible.
type Source string

const (
	SourceHuman     Source = "human"
	SourceModel     Source = "model"     // an LLM judge
	SourceHeuristic Source = "heuristic" // a rule, a regex, a schema check
	SourceUnknown   Source = "unknown"
)

// Limits. A score name becomes a LowCardinality dictionary entry and a
// group-by key; a tenant looping a UUID into one would be the same cardinality
// failure that the attribution labels are capped to prevent.
const (
	MaxNameLen     = 64
	MaxCategoryLen = 128
	MaxCommentLen  = 1024
	MaxBatch       = 1000
)

// Sentinel errors owned by this package.
var (
	ErrNoTenant      = errors.New("score: tenant is required")
	ErrNoTarget      = errors.New("score: a trace id is required")
	ErrNoName        = errors.New("score: name is required")
	ErrBadName       = errors.New("score: name must be lowercase letters, digits, underscore or dot")
	ErrBadKind       = errors.New("score: unknown kind")
	ErrBadValue      = errors.New("score: value is not usable for this kind")
	ErrBatchTooLarge = errors.New("score: too many scores in one request")
)

// Score is one measurement of one call or run.
type Score struct {
	TenantID string

	// TraceID is required; SpanID is optional. A judge scoring a single model
	// call names the span. A human rating the outcome of a five-step agent run
	// can only name the trace, because no individual call is the thing they
	// judged.
	TraceID string
	SpanID  string

	Name string
	Kind Kind

	// Value is the number for numeric and boolean kinds. For categorical it is
	// unused and Category carries the label.
	Value    float64
	Category string

	Source  Source
	Comment string

	// ObservedAt is when the score was produced, which is not when the call
	// happened. Both are kept: the gap is how stale a quality signal is.
	ObservedAt time.Time
}

// ID is the natural key. One score per name per target, so a re-run of a judge
// replaces its previous verdict rather than accumulating duplicates that would
// skew the average.
func (s Score) ID() string {
	return s.TenantID + ":" + s.TraceID + ":" + s.SpanID + ":" + s.Name
}

// Numeric returns the value to average, and whether averaging is meaningful.
// Categorical scores return false: the mean of "helpful" and "refused" is not
// a number anyone should see.
func (s Score) Numeric() (float64, bool) {
	switch s.Kind {
	case KindNumeric, KindBoolean:
		return s.Value, true
	default:
		return 0, false
	}
}

// Validate rejects scores that cannot be stored or aggregated.
func (s Score) Validate() error {
	if strings.TrimSpace(s.TenantID) == "" {
		return ErrNoTenant
	}
	if strings.TrimSpace(s.TraceID) == "" {
		return ErrNoTarget
	}
	if s.Name == "" {
		return ErrNoName
	}
	if len(s.Name) > MaxNameLen || !validName(s.Name) {
		return fmt.Errorf("%w: %q", ErrBadName, s.Name)
	}

	switch s.Kind {
	case KindNumeric:
		if isNaNOrInf(s.Value) {
			return fmt.Errorf("%w: %v is not a finite number", ErrBadValue, s.Value)
		}
	case KindBoolean:
		if s.Value != 0 && s.Value != 1 {
			return fmt.Errorf("%w: a boolean score must be 0 or 1, got %v", ErrBadValue, s.Value)
		}
	case KindCategorical:
		if strings.TrimSpace(s.Category) == "" {
			return fmt.Errorf("%w: a categorical score needs a category", ErrBadValue)
		}
		if len(s.Category) > MaxCategoryLen {
			return fmt.Errorf("%w: category is %d bytes, limit %d", ErrBadValue, len(s.Category), MaxCategoryLen)
		}
	default:
		return fmt.Errorf("%w: %q", ErrBadKind, s.Kind)
	}

	if len(s.Comment) > MaxCommentLen {
		return fmt.Errorf("score: comment is %d bytes, limit %d", len(s.Comment), MaxCommentLen)
	}
	return nil
}

// Normalise applies defaults and trims transport artefacts.
func (s Score) Normalise(now time.Time) Score {
	s.TenantID = strings.TrimSpace(s.TenantID)
	s.TraceID = strings.ToLower(strings.TrimSpace(s.TraceID))
	s.SpanID = strings.ToLower(strings.TrimSpace(s.SpanID))
	s.Name = strings.ToLower(strings.TrimSpace(s.Name))
	s.Category = strings.TrimSpace(s.Category)

	if s.Kind == "" {
		s.Kind = KindNumeric
	}
	if s.Source == "" {
		s.Source = SourceUnknown
	}
	if s.ObservedAt.IsZero() {
		s.ObservedAt = now
	}
	s.ObservedAt = s.ObservedAt.UTC()
	return s
}

// ParseKind resolves a caller-supplied kind.
func ParseKind(v string) (Kind, error) {
	k := Kind(strings.ToLower(strings.TrimSpace(v)))
	switch k {
	case "":
		return KindNumeric, nil
	case KindNumeric, KindBoolean, KindCategorical:
		return k, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrBadKind, v)
	}
}

// ParseSource resolves a caller-supplied source, defaulting to unknown rather
// than guessing. Claiming a machine judgement was a human one would make the
// number look more authoritative than it is.
func ParseSource(v string) Source {
	switch Source(strings.ToLower(strings.TrimSpace(v))) {
	case SourceHuman:
		return SourceHuman
	case SourceModel:
		return SourceModel
	case SourceHeuristic:
		return SourceHeuristic
	default:
		return SourceUnknown
	}
}

// ParseValue reads a score value that arrived as a string, which is how the
// inline span attributes carry it.
func ParseValue(v string) (float64, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "pass", "yes":
		return 1, nil
	case "false", "fail", "no":
		return 0, nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", ErrBadValue, v)
	}
	if isNaNOrInf(f) {
		return 0, fmt.Errorf("%w: %q is not finite", ErrBadValue, v)
	}
	return f, nil
}

func validName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func isNaNOrInf(f float64) bool {
	return f != f || f > 1e308 || f < -1e308
}
