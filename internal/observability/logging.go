// Package observability wires logs, metrics and traces.
//
// We instrument ourselves with the same conventions we ask customers to use.
// A cost platform that cannot explain its own pipeline lag has no standing to
// explain anyone else's spend.
package observability

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
)

type ctxKey int

const (
	tenantKey ctxKey = iota
	requestIDKey
)

// WithTenant tags a context with the tenant it is acting for.
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, tenantKey, tenantID)
}

// TenantFrom returns the tenant a context is acting for, if any.
func TenantFrom(ctx context.Context) string {
	v, _ := ctx.Value(tenantKey).(string)
	return v
}

// WithRequestID tags a context with a request identifier.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// RequestIDFrom returns the request identifier, if any.
func RequestIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey).(string)
	return v
}

// NewLogger builds the process logger.
//
// Every line carries tenant_id when the context has one. That is not a
// nicety: in a multi-tenant cost pipeline the first question about any log
// line is whose data it concerns, and a line that cannot answer it is nearly
// useless during an incident. Threading it through the handler rather than
// through every call site is what makes it actually happen.
func NewLogger(cfg config.Log, service, env string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(cfg.Level)}

	var base slog.Handler
	if strings.EqualFold(cfg.Format, "text") {
		base = slog.NewTextHandler(os.Stdout, opts)
	} else {
		base = slog.NewJSONHandler(os.Stdout, opts)
	}

	return slog.New(&contextHandler{Handler: base}).With(
		slog.String("service", service),
		slog.String("env", env),
	)
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// contextHandler promotes context values onto every record.
type contextHandler struct{ slog.Handler }

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if tenant := TenantFrom(ctx); tenant != "" {
		r.AddAttrs(slog.String("tenant_id", tenant))
	}
	if id := RequestIDFrom(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if tid := traceIDFrom(ctx); tid != "" {
		r.AddAttrs(slog.String("trace_id", tid))
	}
	return h.Handler.Handle(ctx, r)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithGroup(name)}
}
