package observability

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
)

// ShutdownFunc flushes and stops telemetry. Always call it: an exporter that
// is not drained on shutdown loses the spans describing the shutdown, which
// are the ones anyone actually wants.
type ShutdownFunc func(context.Context) error

func traceIDFrom(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasTraceID() {
		return ""
	}
	return sc.TraceID().String()
}

// Tracer returns a named tracer for a package.
func Tracer(name string) trace.Tracer { return otel.Tracer(name) }

// InitTracing configures the global tracer provider and propagators.
//
// With no OTLP endpoint configured this still installs the W3C propagators and
// returns a no-op shutdown. Propagation must work even when nothing is
// exported, because trace context is how a customer's spans stay stitched to
// ours — dropping it locally would break their traces, not just our own.
func InitTracing(ctx context.Context, cfg config.Telemetry, service, env, version string) (ShutdownFunc, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	if cfg.OTLPEndpoint == "" {
		return func(context.Context) error { return nil }, nil
	}

	exp, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(cfg.OTLPEndpoint),
		otlptracehttp.WithTimeout(10*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("observability: otlp exporter: %w", err)
	}

	res, err := resource.New(ctx, resource.WithAttributes(
		attribute.String("service.name", service),
		attribute.String("service.version", version),
		attribute.String("deployment.environment.name", env),
	))
	if err != nil {
		return nil, fmt.Errorf("observability: resource: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		// Head sampling with parent respect: if a customer sampled a trace in,
		// we keep our part of it. Sampling our own spans independently of the
		// caller produces traces with holes exactly where the handoff is.
		sdktrace.WithSampler(sdktrace.ParentBased(
			sdktrace.TraceIDRatioBased(cfg.SampleRatio),
		)),
	)
	otel.SetTracerProvider(tp)

	return func(ctx context.Context) error {
		return tp.Shutdown(ctx)
	}, nil
}
