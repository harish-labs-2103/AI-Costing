package enricher

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/harish-labs-2103/AI-Costing/internal/attribution"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// Receiver is the OTLP/HTTP intake.
//
// OTLP rather than a bespoke ingest API, because the customer's spans already
// exist: they are running OpenTelemetry, or a framework that emits it. A
// proprietary endpoint would mean asking every customer to instrument twice.
type Receiver struct {
	svc *Service
	log *slog.Logger
	m   *observability.Metrics
}

// NewReceiver builds the OTLP intake handler.
func NewReceiver(svc *Service, log *slog.Logger, m *observability.Metrics) *Receiver {
	if log == nil {
		log = slog.Default()
	}
	return &Receiver{svc: svc, log: log, m: m}
}

const (
	contentTypeProto = "application/x-protobuf"
	contentTypeJSON  = "application/json"
)

// Handler serves POST /v1/traces.
func (rc *Receiver) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		principal, ok := httpx.PrincipalFrom(ctx)
		if !ok {
			httpx.Unauthorized(w, r, "This endpoint requires an ingest API key.")
			return
		}

		req, contentType, err := decodeExportRequest(r)
		if err != nil {
			httpx.BadRequest(w, r, err.Error(), nil)
			return
		}

		// The tenant comes from the key, never from the payload. A customer
		// who can set their own tenant id on a span can write into another
		// customer's data, and no amount of downstream filtering repairs that.
		spans, skipped := spansFrom(req, principal.TenantID)

		if rc.m != nil {
			rc.m.SpansReceived.WithLabelValues("otlp").Add(float64(len(spans)))
		}

		accepted, rejected, err := rc.svc.Submit(ctx, spans)
		if err != nil {
			if errors.Is(err, ErrQueueFull) {
				// Tell the collector to retry rather than accepting spans we
				// cannot store. OTLP exporters honour Retry-After.
				w.Header().Set("Retry-After", "1")
				httpx.WriteProblem(w, r, httpx.Problem{
					Type:   httpx.TypeRateLimited,
					Title:  "Ingest buffer is full",
					Status: http.StatusServiceUnavailable,
					Detail: "The pipeline is saturated. Retry this batch.",
				})
				return
			}
			httpx.Internal(ctx, rc.log, w, r, err)
			return
		}

		rc.writeSuccess(w, contentType, int64(rejected+skipped), accepted, rejected, skipped)
	}
}

// writeSuccess returns an OTLP ExportTraceServiceResponse.
//
// Rejected spans are reported through partial_success rather than a non-2xx,
// which is what the OTLP spec requires: a 4xx makes the collector retry the
// whole batch forever, including the spans that will never be accepted.
func (rc *Receiver) writeSuccess(w http.ResponseWriter, contentType string, rejected int64, accepted, badSpans, skipped int) {
	resp := &collectorpb.ExportTraceServiceResponse{}
	if rejected > 0 {
		resp.PartialSuccess = &collectorpb.ExportTracePartialSuccess{
			RejectedSpans: rejected,
			ErrorMessage: fmt.Sprintf(
				"accepted %d, rejected %d as unattributable or malformed, ignored %d non-GenAI spans",
				accepted, badSpans, skipped),
		}
	}

	var (
		body []byte
		err  error
	)
	if contentType == contentTypeJSON {
		body, err = protojson.Marshal(resp)
	} else {
		body, err = proto.Marshal(resp)
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// decodeExportRequest reads a protobuf or JSON OTLP payload, gzipped or not.
func decodeExportRequest(r *http.Request) (*collectorpb.ExportTraceServiceRequest, string, error) {
	contentType := contentTypeProto
	if strings.HasPrefix(r.Header.Get("Content-Type"), contentTypeJSON) {
		contentType = contentTypeJSON
	}

	body := r.Body
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, contentType, fmt.Errorf("body is not valid gzip: %w", err)
		}
		defer func() { _ = gz.Close() }()
		body = gz
	}

	raw, err := io.ReadAll(body)
	if err != nil {
		// MaxBytesReader surfaces here when the body exceeds the limit.
		return nil, contentType, fmt.Errorf("could not read request body: %w", err)
	}

	req := &collectorpb.ExportTraceServiceRequest{}
	if contentType == contentTypeJSON {
		if err := protojson.Unmarshal(hexIDsToBase64(raw), req); err != nil {
			return nil, contentType, fmt.Errorf("body is not valid OTLP JSON: %w", err)
		}
		return req, contentType, nil
	}
	if err := proto.Unmarshal(raw, req); err != nil {
		return nil, contentType, fmt.Errorf("body is not a valid OTLP protobuf: %w", err)
	}
	return req, contentType, nil
}

// idFieldPattern matches the three OTLP identifier fields, in either the
// camelCase or snake_case spelling that protojson accepts.
var idFieldPattern = regexp.MustCompile(
	`"(traceId|trace_id|spanId|span_id|parentSpanId|parent_span_id)"\s*:\s*"([0-9a-fA-F]+)"`)

// hexIDsToBase64 rewrites OTLP/JSON identifiers into the form protojson reads.
//
// This exists because of a real, documented divergence: the OTLP/JSON
// specification requires trace and span ids to be hex strings, while protojson
// decodes every `bytes` field as base64. Handing a hex id straight to
// protojson does not fail — a 32-character hex string is also valid base64 —
// it silently decodes to 24 bytes of unrelated data. Every trace id from every
// JSON client would be quietly wrong, and nothing downstream could tell.
//
// Length is what distinguishes the two encodings, so the conversion is safe in
// both directions: a hex trace id is 32 characters and a base64 one is 24; a
// hex span id is 16 and a base64 one is 12. Anything that is not exactly the
// hex length is left alone for protojson to handle.
func hexIDsToBase64(raw []byte) []byte {
	return idFieldPattern.ReplaceAllFunc(raw, func(match []byte) []byte {
		groups := idFieldPattern.FindSubmatch(match)
		if groups == nil {
			return match
		}
		field, value := groups[1], groups[2]

		switch len(value) {
		case 32, 16: // hex-encoded trace id, hex-encoded span id
		default:
			return match
		}

		decoded, err := hex.DecodeString(string(value))
		if err != nil {
			return match
		}
		return []byte(`"` + string(field) + `":"` + base64.StdEncoding.EncodeToString(decoded) + `"`)
	})
}

// spansFrom converts an OTLP payload into domain spans.
//
// Returns the GenAI spans and a count of everything else. Customers point
// their whole collector pipeline at us — HTTP server spans, database spans,
// the lot — and silently ignoring the non-AI ones is correct, but the count
// must be reported so "why is my span count lower than my trace count" has an
// answer.
func spansFrom(req *collectorpb.ExportTraceServiceRequest, tenantID string) (genai []span.Span, skipped int) {
	for _, rs := range req.GetResourceSpans() {
		resourceAttrs := attrsToMap(rs.GetResource().GetAttributes())

		for _, ss := range rs.GetScopeSpans() {
			for _, protoSpan := range ss.GetSpans() {
				attrs := make(map[string]string, len(resourceAttrs)+len(protoSpan.GetAttributes())+1)
				for k, v := range resourceAttrs {
					attrs[k] = v
				}
				// Span attributes win over resource attributes: the resource
				// describes the process, the span describes the call, and the
				// call is more specific.
				for k, v := range attrsToMap(protoSpan.GetAttributes()) {
					attrs[k] = v
				}
				attrs[attribution.KeyTenantID] = tenantID

				s := span.Span{
					TraceID:   hex.EncodeToString(protoSpan.GetTraceId()),
					SpanID:    hex.EncodeToString(protoSpan.GetSpanId()),
					ParentID:  hex.EncodeToString(protoSpan.GetParentSpanId()),
					Name:      protoSpan.GetName(),
					StartTime: unixNano(protoSpan.GetStartTimeUnixNano()),
					EndTime:   unixNano(protoSpan.GetEndTimeUnixNano()),
					Status:    statusFrom(protoSpan.GetStatus()),
				}
				s.ApplyAttributes(attrs)

				if !isGenAI(s, attrs) {
					skipped++
					continue
				}
				genai = append(genai, s)
			}
		}
	}
	return genai, skipped
}

// isGenAI decides whether a span describes a model call.
//
// Presence of a model is the test, not the span name. Names are set by
// whichever framework produced the span and range from "chat gpt-4o" to
// "ChatOpenAI.invoke" to "POST"; the semantic convention attributes are the
// only thing that is stable across them.
func isGenAI(s span.Span, attrs map[string]string) bool {
	if s.BillingModel() != "" {
		return true
	}
	if s.Provider != span.ProviderUnknown {
		return true
	}
	_, hasIn := attrs[span.AttrUsageInputTokens]
	_, hasOut := attrs[span.AttrUsageOutputTokens]
	return hasIn || hasOut
}

func unixNano(v uint64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(0, int64(v)).UTC()
}

func statusFrom(st *tracepb.Status) span.Status {
	switch st.GetCode() {
	case tracepb.Status_STATUS_CODE_OK:
		return span.StatusOK
	case tracepb.Status_STATUS_CODE_ERROR:
		return span.StatusError
	default:
		return span.StatusUnset
	}
}

// attrsToMap flattens OTLP attribute values to strings.
//
// Everything becomes a string because the domain treats attributes as opaque
// and re-parses only the handful it understands. Keeping the OTLP union type
// alive past this boundary would leak protobuf into every package that touches
// an attribute.
func attrsToMap(attrs []*commonpb.KeyValue) map[string]string {
	out := make(map[string]string, len(attrs))
	for _, kv := range attrs {
		if kv == nil || kv.GetKey() == "" {
			continue
		}
		if v, ok := anyValueToString(kv.GetValue()); ok {
			out[kv.GetKey()] = v
		}
	}
	return out
}

func anyValueToString(v *commonpb.AnyValue) (string, bool) {
	if v == nil {
		return "", false
	}
	switch value := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return value.StringValue, true
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(value.IntValue, 10), true
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(value.DoubleValue, 'f', -1, 64), true
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(value.BoolValue), true
	case *commonpb.AnyValue_ArrayValue:
		parts := make([]string, 0, len(value.ArrayValue.GetValues()))
		for _, item := range value.ArrayValue.GetValues() {
			if s, ok := anyValueToString(item); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ","), true
	default:
		// Bytes and nested key-value lists are not used by the GenAI
		// conventions; dropping them keeps the attribute map flat.
		return "", false
	}
}
