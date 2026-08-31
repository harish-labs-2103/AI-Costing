// Package enricher orchestrates the write path: a span arrives, is attributed,
// priced, and written.
//
// It holds no business rules. Attribution rules live in internal/attribution,
// pricing rules in internal/pricing, and the money arithmetic in internal/cost.
// What lives here is sequencing, batching and back pressure — the things that
// are about running the pipeline rather than about being right.
package enricher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/cost"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/score"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// Store is the write side, as this package needs it.
type Store interface {
	WriteRecords(ctx context.Context, records []cost.Record) error
}

// ScoreStore is the quality write side.
//
// Separate from Store and optional: a deployment that has not turned quality
// on should not have to supply one, and inline scores are a side channel on
// the span rather than part of costing it.
type ScoreStore interface {
	WriteScores(ctx context.Context, scores []score.Score) error
}

// PriceResolver is the pricing lookup, as this package needs it.
//
// Two methods rather than a dependency on *pricing.Resolver, so the enricher's
// tests can drive pricing failures — the unpriced-model path is the one most
// likely to be wrong and least likely to be exercised by accident.
type PriceResolver interface {
	Resolve(ctx context.Context, key pricing.Key, at time.Time) (pricing.Price, error)
	SnapshotAge() time.Duration
}

// ErrQueueFull is returned when the buffer cannot accept a span within the
// enqueue deadline.
//
// Surfaced to the caller rather than swallowed, so intake can answer 503 and
// let the OTel collector's retry do its job. A cost pipeline that drops spans
// under load produces an under-count that nothing downstream can detect, and
// an under-count is indistinguishable from a customer spending less.
var ErrQueueFull = errors.New("enricher: intake queue is full")

// Service enriches spans and writes them in batches.
type Service struct {
	prices PriceResolver
	store  Store
	scores ScoreStore
	cfg    config.Enricher
	log    *slog.Logger
	m      *observability.Metrics

	queue chan cost.Record
	now   func() time.Time

	// enqueueTimeout bounds how long intake waits for buffer space before
	// shedding load upstream. Short: the collector retries, the client does
	// not, and holding an HTTP request open helps nobody.
	enqueueTimeout time.Duration
}

// WithScoreStore enables extraction of scores carried inline on spans.
func (s *Service) WithScoreStore(store ScoreStore) *Service {
	s.scores = store
	return s
}

// New builds the service. Run must be called for anything to be written.
func New(prices PriceResolver, store Store, cfg config.Enricher, log *slog.Logger, m *observability.Metrics) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		prices:         prices,
		store:          store,
		cfg:            cfg,
		log:            log,
		m:              m,
		queue:          make(chan cost.Record, cfg.QueueSize),
		now:            time.Now,
		enqueueTimeout: 250 * time.Millisecond,
	}
}

// Enrich attributes and prices one span.
//
// Pure with respect to the pipeline: no queueing, no writing. A span whose
// model has no rate card entry still produces a Record — with unknown
// confidence and a zero total — because the alternative is discarding evidence
// that the call happened at all, and "we have no record of it" is a worse
// answer than "we could not price it".
func (s *Service) Enrich(ctx context.Context, sp span.Span) (cost.Record, error) {
	start := s.now()

	if err := sp.Validate(); err != nil {
		return cost.Record{}, err
	}

	baggage := attribution.FromSpan(sp)
	if err := baggage.Validate(); err != nil {
		return cost.Record{}, err
	}

	rateCardAge := s.prices.SnapshotAge()
	if s.m != nil {
		// Feed the gauge from the value we already have. Registering a gauge
		// and never setting it is worse than not having one: it reads zero
		// forever, and an operator watching for a stuck rate card sees a
		// permanently fresh one.
		s.m.PriceCacheAge.Set(rateCardAge.Seconds())
	}

	rec := cost.Record{
		Span:          sp,
		Attribution:   baggage,
		EnrichedAt:    start,
		RateCardAge:   rateCardAge,
		SchemaVersion: cost.SchemaVersion,
	}

	// The tenant is part of the pricing key: a customer's own rate for a
	// self-hosted model, or a negotiated rate, applies to them and nobody else.
	key := pricing.Key{
		TenantID: baggage.TenantID,
		Provider: sp.Provider,
		Model:    sp.BillingModel(),
		Region:   sp.Region,
	}
	price, err := s.prices.Resolve(ctx, key, sp.StartTime)
	if err != nil {
		if !errors.Is(err, pricing.ErrPriceNotFound) {
			return cost.Record{}, fmt.Errorf("enricher: resolve price for %s: %w", key, err)
		}
		if s.m != nil {
			s.m.PriceLookupMiss.WithLabelValues(string(sp.Provider)).Inc()
		}
		s.log.WarnContext(ctx, "no rate card entry; storing span with unknown cost",
			"provider", sp.Provider, "model", sp.BillingModel(), "region", sp.Region)
		rec.Cost = cost.Cost{Confidence: cost.ConfidenceUnknown, Currency: "USD"}
		s.observeEnriched(sp, rec.Cost, start)
		return rec, nil
	}

	c, err := cost.Calculate(sp, price)
	if err != nil && !errors.Is(err, cost.ErrUsageUnknown) {
		return cost.Record{}, fmt.Errorf("enricher: calculate cost for %s: %w", rec.ID(), err)
	}
	rec.Cost = c

	s.observeEnriched(sp, c, start)
	return rec, nil
}

func (s *Service) observeEnriched(sp span.Span, c cost.Cost, start time.Time) {
	if s.m == nil {
		return
	}
	s.m.EnrichDuration.Observe(s.now().Sub(start).Seconds())
	s.m.SpansEnriched.WithLabelValues(string(sp.Provider), string(c.Confidence)).Inc()
}

// Submit enriches spans and queues them for writing.
//
// Returns the number accepted and the first error encountered. Partial
// acceptance is intentional: one malformed span in a batch of five hundred
// must not cost the other four hundred and ninety-nine, and OTLP has a partial
// success response precisely for this.
func (s *Service) Submit(ctx context.Context, spans []span.Span) (accepted, rejected int, err error) {
	// Indexed rather than ranged by value: a span is a few hundred bytes and
	// this loop runs once per ingested call.
	for i := range spans {
		sp := spans[i]
		rec, enrichErr := s.Enrich(ctx, sp)
		if enrichErr != nil {
			rejected++
			if s.m != nil {
				s.m.SpansRejected.WithLabelValues(rejectReason(enrichErr)).Inc()
			}
			s.log.DebugContext(ctx, "span rejected", "error", enrichErr, "span_id", sp.SpanID)
			continue
		}
		if qErr := s.enqueue(ctx, rec); qErr != nil {
			return accepted, rejected, qErr
		}
		accepted++

		s.recordInlineScores(ctx, rec)
	}
	return accepted, rejected, nil
}

// recordInlineScores writes any scores the span carried on itself.
//
// Best effort and out of band: a failure here is logged and never propagated.
// The span is already accepted and its cost is already queued, and losing a
// quality annotation is not worth rejecting spend data over.
func (s *Service) recordInlineScores(ctx context.Context, rec cost.Record) {
	if s.scores == nil {
		return
	}
	inline := score.FromAttributes(
		rec.Attribution.TenantID, rec.Span.TraceID, rec.Span.SpanID,
		rec.Span.Attributes, rec.Span.EndTime,
	)
	if len(inline) == 0 {
		return
	}
	if err := s.scores.WriteScores(ctx, inline); err != nil {
		s.log.WarnContext(ctx, "inline scores were not stored; the span and its cost were",
			"error", err, "scores", len(inline), "trace_id", rec.Span.TraceID)
	}
}

func (s *Service) enqueue(ctx context.Context, rec cost.Record) error {
	timer := time.NewTimer(s.enqueueTimeout)
	defer timer.Stop()

	select {
	case s.queue <- rec:
		if s.m != nil {
			s.m.QueueDepth.Set(float64(len(s.queue)))
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		if s.m != nil {
			s.m.SpansDropped.WithLabelValues("queue_full").Inc()
		}
		return ErrQueueFull
	}
}

// Run drains the queue into the store until ctx is cancelled.
//
// One writer. ClickHouse wants few, large inserts; adding writers multiplies
// parts without multiplying throughput. Concurrency belongs upstream of the
// queue, not downstream of it.
func (s *Service) Run(ctx context.Context) error {
	batch := make([]cost.Record, 0, s.cfg.BatchSize)
	ticker := time.NewTicker(s.cfg.FlushInterval.D())
	defer ticker.Stop()

	flush := func(reason string) {
		if len(batch) == 0 {
			return
		}
		// A cancelled context must not prevent the final flush; the spans are
		// already accepted and losing them on shutdown is still data loss.
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()

		if err := s.store.WriteRecords(writeCtx, batch); err != nil {
			if s.m != nil {
				s.m.SpansDropped.WithLabelValues("write_failed").Add(float64(len(batch)))
			}
			s.log.ErrorContext(ctx, "batch write failed; spans lost",
				"error", err, "rows", len(batch), "reason", reason)
		} else {
			s.log.DebugContext(ctx, "batch written", "rows", len(batch), "reason", reason)
		}
		batch = batch[:0]
		if s.m != nil {
			s.m.QueueDepth.Set(float64(len(s.queue)))
		}
	}

	for {
		select {
		case <-ctx.Done():
			// Drain whatever is already buffered before returning.
			for {
				select {
				case rec := <-s.queue:
					batch = append(batch, rec)
					if len(batch) >= s.cfg.BatchSize {
						flush("shutdown")
					}
				default:
					flush("shutdown")
					return ctx.Err()
				}
			}

		case rec := <-s.queue:
			batch = append(batch, rec)
			if len(batch) >= s.cfg.BatchSize {
				flush("full")
			}

		case <-ticker.C:
			flush("interval")
		}
	}
}

// QueueDepth is the current buffer occupancy, for health endpoints.
func (s *Service) QueueDepth() int { return len(s.queue) }

func rejectReason(err error) string {
	switch {
	case errors.Is(err, attribution.ErrNoTenant):
		return "no_tenant"
	case errors.Is(err, attribution.ErrTooManyLabels):
		return "label_cardinality"
	case errors.Is(err, span.ErrNoModel):
		return "no_model"
	case errors.Is(err, span.ErrNoTraceID), errors.Is(err, span.ErrNoSpanID):
		return "no_identity"
	default:
		return "invalid"
	}
}
