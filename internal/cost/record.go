package cost

import (
	"fmt"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// SchemaVersion is stamped on every record. Cost data is kept for years and
// recomputed from the log; a stored record that does not say which version of
// the enrichment rules produced it cannot be compared to a replay.
const SchemaVersion = 1

// Record is one enriched span: what happened, whose it is, and what it cost.
//
// It lives here, with the calculator, rather than in the enricher service,
// because the storage layer needs it and storage must never import a service
// package. Composition only — no behaviour beyond validation and identity.
type Record struct {
	Span        span.Span
	Attribution attribution.Baggage
	Cost        Cost

	// EnrichedAt is when we priced it, distinct from when the call happened.
	// The gap between the two is the pipeline lag customers see.
	EnrichedAt time.Time

	// RateCardAge is how stale the in-process rate card was at pricing time.
	// Recorded rather than assumed, so a mispricing traced to a stuck refresh
	// is provable after the fact.
	RateCardAge time.Duration

	SchemaVersion int
}

// ID is the natural key of a record: one row per span, forever.
//
// Deterministic and derived from the span itself, so a replay of the same
// input produces the same key and collapses into the same row rather than
// double-counting the spend.
func (r Record) ID() string {
	return r.Span.TraceID + ":" + r.Span.SpanID
}

// Validate is the gate before storage.
func (r Record) Validate() error {
	if err := r.Span.Validate(); err != nil {
		return fmt.Errorf("record %s: %w", r.ID(), err)
	}
	if err := r.Attribution.Validate(); err != nil {
		return fmt.Errorf("record %s: %w", r.ID(), err)
	}
	if r.SchemaVersion == 0 {
		return fmt.Errorf("record %s: schema version not stamped", r.ID())
	}
	return nil
}
