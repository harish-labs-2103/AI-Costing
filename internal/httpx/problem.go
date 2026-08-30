// Package httpx holds the HTTP concerns shared by every server binary:
// error shape, request identity, authentication and panic containment.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/harish-labs-2103/AI-Costing/internal/observability"
)

// ContentTypeProblem is the RFC 7807 media type. Using it rather than
// application/json is what lets a client distinguish an error body from a
// successful one without inspecting the status code twice.
const ContentTypeProblem = "application/problem+json"

// Problem is an RFC 7807 error response.
//
// One error shape for the whole API. Clients — including our own dashboard and
// the Python SDK — get to write one error path, and a new endpoint cannot
// invent a fourth way to say "not found".
type Problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`

	// RequestID is the thread from a customer's screenshot to our logs.
	RequestID string `json:"request_id,omitempty"`

	// Errors carries per-field validation problems.
	Errors map[string]string `json:"errors,omitempty"`
}

// Problem type URIs. Stable strings: customers write conditionals against
// them, so they are part of the contract and cannot be reworded freely.
const (
	TypeValidation      = "https://aicost.dev/problems/validation"
	TypeUnauthorized    = "https://aicost.dev/problems/unauthorized"
	TypeForbidden       = "https://aicost.dev/problems/forbidden"
	TypeNotFound        = "https://aicost.dev/problems/not-found"
	TypePayloadTooLarge = "https://aicost.dev/problems/payload-too-large"
	TypeRateLimited     = "https://aicost.dev/problems/rate-limited"
	TypeInternal        = "https://aicost.dev/problems/internal"
)

// WriteProblem renders p. It never returns an error: at this point the only
// remaining failure is a broken connection, which no handler can act on.
func WriteProblem(w http.ResponseWriter, r *http.Request, p Problem) {
	if p.Status == 0 {
		p.Status = http.StatusInternalServerError
	}
	if p.RequestID == "" {
		p.RequestID = observability.RequestIDFrom(r.Context())
	}
	if p.Instance == "" {
		p.Instance = r.URL.Path
	}

	w.Header().Set("Content-Type", ContentTypeProblem)
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// BadRequest reports a malformed or invalid request. detail is shown to the
// caller, so it must describe their input, never our internals.
func BadRequest(w http.ResponseWriter, r *http.Request, detail string, fields map[string]string) {
	WriteProblem(w, r, Problem{
		Type: TypeValidation, Title: "Invalid request", Status: http.StatusBadRequest,
		Detail: detail, Errors: fields,
	})
}

// Unauthorized reports a missing or invalid credential.
func Unauthorized(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="aicost"`)
	WriteProblem(w, r, Problem{
		Type: TypeUnauthorized, Title: "Unauthorized", Status: http.StatusUnauthorized, Detail: detail,
	})
}

// Forbidden reports a valid credential that lacks the required scope.
func Forbidden(w http.ResponseWriter, r *http.Request, detail string) {
	WriteProblem(w, r, Problem{
		Type: TypeForbidden, Title: "Forbidden", Status: http.StatusForbidden, Detail: detail,
	})
}

// NotFound reports a resource that does not exist for this tenant.
func NotFound(w http.ResponseWriter, r *http.Request, detail string) {
	WriteProblem(w, r, Problem{
		Type: TypeNotFound, Title: "Not found", Status: http.StatusNotFound, Detail: detail,
	})
}

// PayloadTooLarge reports a body over the configured limit, and names the limit.
func PayloadTooLarge(w http.ResponseWriter, r *http.Request, limit int64) {
	WriteProblem(w, r, Problem{
		Type: TypePayloadTooLarge, Title: "Payload too large", Status: http.StatusRequestEntityTooLarge,
		Detail: "Request body exceeds the configured limit.",
		Errors: map[string]string{"max_body_bytes": itoa(limit)},
	})
}

// Internal reports a server-side failure.
//
// The error is logged with the request id and deliberately not returned to the
// caller. A SQL string or a hostname in an error body is a free map of the
// system for anyone probing it, and it is never useful to the client — the
// request id is.
func Internal(ctx context.Context, log *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		// The client hung up. Nothing failed; no alarm should be raised.
		return
	}
	log.ErrorContext(ctx, "request failed", "error", err, "path", r.URL.Path, "method", r.Method)
	WriteProblem(w, r, Problem{
		Type: TypeInternal, Title: "Internal error", Status: http.StatusInternalServerError,
		Detail: "The request could not be completed. Quote the request id when reporting this.",
	})
}

func itoa(v int64) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}
