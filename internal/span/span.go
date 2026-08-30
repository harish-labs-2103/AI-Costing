// Package span holds the core domain type for a single AI model invocation.
//
// Nothing in this package knows about databases, HTTP, or OpenTelemetry
// transport. It has no persistence or transport struct tags by design: the
// moment a domain type carries `db:` tags, schema changes start dictating
// domain shape.
package span

import (
	"errors"
	"fmt"
	"time"
)

// Provider identifies the upstream that served the request. Values match the
// OpenTelemetry `gen_ai.system` semantic convention so that spans emitted by
// third-party instrumentation land in the right adapter without translation.
type Provider string

const (
	ProviderUnknown     Provider = ""
	ProviderOpenAI      Provider = "openai"
	ProviderAnthropic   Provider = "anthropic"
	ProviderBedrock     Provider = "aws.bedrock"
	ProviderAzureOpenAI Provider = "azure.ai.openai"
	ProviderGemini      Provider = "gcp.gemini"
)

// Operation is the kind of call made. Cost differs by operation for the same
// model — embeddings and chat are priced separately.
type Operation string

const (
	OperationUnknown    Operation = ""
	OperationChat       Operation = "chat"
	OperationEmbedding  Operation = "embeddings"
	OperationCompletion Operation = "text_completion"
)

// Status is the outcome of the call. Failed calls can still cost money: a
// request that streamed 400 tokens before erroring is billed for them.
type Status string

const (
	StatusUnset Status = "unset"
	StatusOK    Status = "ok"
	StatusError Status = "error"
)

// Sentinel errors owned by this package.
var (
	ErrNoTraceID      = errors.New("span: trace id is empty")
	ErrNoSpanID       = errors.New("span: span id is empty")
	ErrNoModel        = errors.New("span: no request or response model")
	ErrNoStartTime    = errors.New("span: start time is zero")
	ErrEndBeforeStart = errors.New("span: end time precedes start time")
)

// Span is one model invocation, normalised across providers.
type Span struct {
	TraceID  string
	SpanID   string
	ParentID string
	Name     string

	StartTime time.Time
	EndTime   time.Time

	Provider  Provider
	Operation Operation

	// RequestModel is what the caller asked for ("gpt-4o"); ResponseModel is
	// what the provider actually served ("gpt-4o-2024-08-06"). They differ
	// whenever an alias is used, and the invoice is written against the
	// response model. Pricing must resolve against BillingModel, never the
	// request model, or every aliased call is mispriced on the day the alias
	// moves.
	RequestModel  string
	ResponseModel string

	// Region matters for Bedrock and Azure, where the same model has
	// different per-token rates by deployment region.
	Region string

	Streaming bool
	Usage     Usage
	Status    Status

	// Attributes carries everything that was not promoted to a field, so no
	// customer signal is lost between intake and storage. Attribution
	// baggage is read from here by the attribution package.
	Attributes map[string]string
}

// BillingModel is the model identifier cost must be resolved against.
func (s Span) BillingModel() string {
	if s.ResponseModel != "" {
		return s.ResponseModel
	}
	return s.RequestModel
}

// Duration is the wall time of the call. Zero if the span never ended.
func (s Span) Duration() time.Duration {
	if s.StartTime.IsZero() || s.EndTime.IsZero() {
		return 0
	}
	return s.EndTime.Sub(s.StartTime)
}

// Attribute returns a raw attribute and whether it was present.
func (s Span) Attribute(key string) (string, bool) {
	v, ok := s.Attributes[key]
	return v, ok
}

// Validate rejects spans that cannot be costed or attributed. It is
// deliberately strict: a span that reaches storage without a model is a span
// whose cost can never be reconstructed.
func (s Span) Validate() error {
	switch {
	case s.TraceID == "":
		return ErrNoTraceID
	case s.SpanID == "":
		return ErrNoSpanID
	case s.BillingModel() == "":
		return fmt.Errorf("%w (provider %q)", ErrNoModel, s.Provider)
	case s.StartTime.IsZero():
		return ErrNoStartTime
	case !s.EndTime.IsZero() && s.EndTime.Before(s.StartTime):
		return ErrEndBeforeStart
	}
	return nil
}
