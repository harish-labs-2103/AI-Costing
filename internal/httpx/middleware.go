package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/observability"
)

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middleware so that the first listed runs outermost. Request id
// before logging before auth, so an authentication failure is still logged
// with an id the customer can quote.
func Chain(h http.Handler, mw ...Middleware) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// HeaderRequestID is both read and written, so a customer who already has a
// correlation id keeps it instead of getting a second one.
const HeaderRequestID = "X-Request-Id"

// RequestID assigns an identifier to every request and echoes it back.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimSpace(r.Header.Get(HeaderRequestID))
			if id == "" || len(id) > 128 {
				id = newRequestID()
			}
			w.Header().Set(HeaderRequestID, id)
			next.ServeHTTP(w, r.WithContext(observability.WithRequestID(r.Context(), id)))
		})
	}
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is not recoverable and not worth a branch in
		// every handler; a time-based id keeps the request traceable.
		return "req-" + time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b[:])
}

// Recover turns a panic into a 500 rather than a dropped connection and a
// dead process.
//
// A panic in one tenant's request must not take down enrichment for every
// other tenant sharing the process. The stack goes to the log; the client gets
// a request id.
func Recover(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec) // the server's own signal; let it through
				}
				log.ErrorContext(ctx, "panic in handler",
					"panic", rec, "path", r.URL.Path, "method", r.Method,
					"stack", stack())
				WriteProblem(w, r, Problem{
					Type: TypeInternal, Title: "Internal error", Status: http.StatusInternalServerError,
					Detail: "The request could not be completed. Quote the request id when reporting this.",
				})
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// statusRecorder captures the status code for the access log.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// Flush lets streaming handlers through unchanged.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// AccessLog emits one line per request.
func AccessLog(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			if rec.status == 0 {
				rec.status = http.StatusOK
			}

			level := slog.LevelInfo
			if rec.status >= 500 {
				level = slog.LevelError
			}
			log.Log(r.Context(), level, "http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"bytes", rec.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}

// MaxBytes bounds the request body.
//
// Set before any handler reads, because an unbounded body is a memory
// exhaustion vector that no amount of care inside the handler can fix.
func MaxBytes(limit int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > limit {
				PayloadTooLarge(w, r, limit)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// Principal is an authenticated caller.
type Principal struct {
	TenantID string
	KeyID    string
	Scope    string
}

// Scopes. Ingest keys are handed to customer applications and end up in
// deployment configs everywhere; they must not also be able to read a
// tenant's cost data.
const (
	ScopeIngest = "ingest"
	ScopeQuery  = "query"
	ScopeAdmin  = "admin"
)

// Allows reports whether the principal may perform an action requiring want.
// Admin implies everything; nothing else implies anything.
func (p Principal) Allows(want string) bool {
	return p.Scope == ScopeAdmin || p.Scope == want
}

// ErrUnauthenticated is returned by an Authenticator for an unknown, revoked
// or malformed key. One error for all three: telling a caller which of those
// it was is a free oracle for enumerating valid keys.
var ErrUnauthenticated = errors.New("httpx: unauthenticated")

// Authenticator resolves a presented key to a principal.
//
// Declared here, where it is consumed, and implemented in
// internal/storage/postgres. That is what lets every middleware test run
// against a two-line fake instead of a database.
type Authenticator interface {
	Authenticate(ctx context.Context, key string) (Principal, error)
}

type principalKey struct{}

// WithPrincipal attaches an authenticated principal to a context.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the authenticated principal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Authenticate requires a bearer key with the given scope.
//
// The tenant is taken from the key and put on the context; it is never read
// from the request body or a query parameter. A tenant id a caller can choose
// is a tenant id a caller can change, and that is the whole isolation boundary
// of a multi-tenant cost platform.
func Authenticate(auth Authenticator, scope string, log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, ok := bearerToken(r)
			if !ok {
				Unauthorized(w, r, "Provide an API key as 'Authorization: Bearer <key>'.")
				return
			}

			principal, err := auth.Authenticate(r.Context(), key)
			if err != nil {
				if !errors.Is(err, ErrUnauthenticated) {
					Internal(r.Context(), log, w, r, err)
					return
				}
				Unauthorized(w, r, "The API key is not valid.")
				return
			}
			if !principal.Allows(scope) {
				Forbidden(w, r, "This API key does not have the '"+scope+"' scope.")
				return
			}

			ctx := WithPrincipal(r.Context(), principal)
			ctx = observability.WithTenant(ctx, principal.TenantID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(h[len(prefix):])
	return token, token != ""
}
