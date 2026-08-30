package observability

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// namespace prefixes every metric this process exports.
const (
	namespace         = "aicost"
	subsystemEnricher = "enricher"
)

// Metrics is the instrument set for the enrichment pipeline.
//
// Labels are deliberately low-cardinality — provider, not model; reason, not
// message. A tenant_id label here would create one time series per customer
// per instrument and take the monitoring stack down before the product ever
// scaled, so per-tenant numbers live in ClickHouse where they belong.
type Metrics struct {
	SpansReceived *prometheus.CounterVec // by source
	SpansEnriched *prometheus.CounterVec // by provider, confidence
	SpansDropped  *prometheus.CounterVec // by reason — the number that must stay at zero
	SpansRejected *prometheus.CounterVec // by reason

	EnrichDuration prometheus.Histogram
	WriteDuration  *prometheus.HistogramVec // by outcome
	WriteBatchSize prometheus.Histogram

	QueueDepth      prometheus.Gauge
	PriceCacheAge   prometheus.Gauge
	PriceLookupMiss *prometheus.CounterVec // by provider

	registry *prometheus.Registry
}

// NewMetrics builds and registers the instrument set.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		registry: reg,
		SpansReceived: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "spans_received_total",
			Help: "Spans accepted at intake.",
		}, []string{"source"}),
		SpansEnriched: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "spans_enriched_total",
			Help: "Spans priced and queued for write, by pricing confidence.",
		}, []string{"provider", "confidence"}),
		SpansDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "spans_dropped_total",
			Help: "Spans discarded without being stored. Any non-zero value is lost customer spend.",
		}, []string{"reason"}),
		SpansRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "spans_rejected_total",
			Help: "Spans refused at intake as malformed or unattributable.",
		}, []string{"reason"}),
		EnrichDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "enrich_duration_seconds",
			Help:    "Time to price one span.",
			Buckets: prometheus.ExponentialBuckets(0.00001, 3, 10),
		}),
		WriteDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "storage", Name: "write_duration_seconds",
			Help:    "Time to write one batch to ClickHouse.",
			Buckets: prometheus.DefBuckets,
		}, []string{"outcome"}),
		WriteBatchSize: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "storage", Name: "write_batch_rows",
			Help:    "Rows per ClickHouse insert. Small batches mean too many parts.",
			Buckets: prometheus.ExponentialBuckets(1, 4, 9),
		}),
		QueueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: subsystemEnricher, Name: "queue_depth",
			Help: "Spans buffered between intake and the writer.",
		}),
		PriceCacheAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "pricing", Name: "rate_card_age_seconds",
			Help: "Age of the in-process rate card snapshot.",
		}),
		PriceLookupMiss: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "pricing", Name: "lookup_miss_total",
			Help: "Models with no rate card entry. Each one is a span we cannot cost.",
		}, []string{"provider"}),
	}

	reg.MustRegister(
		m.SpansReceived, m.SpansEnriched, m.SpansDropped, m.SpansRejected,
		m.EnrichDuration, m.WriteDuration, m.WriteBatchSize,
		m.QueueDepth, m.PriceCacheAge, m.PriceLookupMiss,
	)
	return m
}

// Handler serves the scrape endpoint.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Registry exposes the registry for tests and for additional collectors.
func (m *Metrics) Registry() *prometheus.Registry { return m.registry }
