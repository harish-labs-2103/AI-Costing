package httpx

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeAuth map[string]Principal

func (f fakeAuth) Authenticate(_ context.Context, key string) (Principal, error) {
	p, ok := f[key]
	if !ok {
		return Principal{}, ErrUnauthenticated
	}
	return p, nil
}

func decodeProblem(t *testing.T, res *http.Response) Problem {
	t.Helper()
	if ct := res.Header.Get("Content-Type"); ct != ContentTypeProblem {
		t.Errorf("Content-Type = %q, want %q", ct, ContentTypeProblem)
	}
	var p Problem
	if err := json.NewDecoder(res.Body).Decode(&p); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	return p
}

func TestRequestID_PreservesCallerCorrelationID(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		BadRequest(w, r, "nope", nil)
	}), RequestID())

	req := httptest.NewRequest(http.MethodGet, "/v1/costs", nil)
	req.Header.Set(HeaderRequestID, "customer-correlation-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderRequestID); got != "customer-correlation-1" {
		t.Errorf("echoed request id = %q, want the caller's", got)
	}
	// The same id must appear in the error body, so a customer pasting a JSON
	// response into a ticket is enough to find the request in our logs.
	if p := decodeProblem(t, rec.Result()); p.RequestID != "customer-correlation-1" {
		t.Errorf("problem request id = %q, want the caller's", p.RequestID)
	}
}

func TestRequestID_GeneratedWhenAbsent(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), RequestID())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if got := rec.Header().Get(HeaderRequestID); len(got) != 32 {
		t.Errorf("generated request id = %q, want 32 hex chars", got)
	}
}

func TestRecover_PanicBecomesProblemNotDroppedConnection(t *testing.T) {
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("pricing table is nil")
	}), RequestID(), Recover(quietLogger()))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/costs", nil))

	res := rec.Result()
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
	p := decodeProblem(t, res)
	if strings.Contains(p.Detail, "pricing table") {
		t.Errorf("panic message leaked to the client: %q", p.Detail)
	}
	if p.RequestID == "" {
		t.Error("a 500 with no request id cannot be traced from a customer report")
	}
}

func TestAuthenticate_RejectsMissingAndUnknownKeys(t *testing.T) {
	auth := fakeAuth{"good-key": {TenantID: "acme", KeyID: "k1", Scope: ScopeQuery}}
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler must not run for an unauthenticated request")
	}), RequestID(), Authenticate(auth, ScopeQuery, quietLogger()))

	for _, tc := range []struct{ name, header string }{
		{"no header", ""},
		{"wrong scheme", "Basic abc"},
		{"unknown key", "Bearer nope"},
		{"empty bearer", "Bearer "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/costs", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if rec.Header().Get("WWW-Authenticate") == "" {
				t.Error("401 must say how to authenticate")
			}
		})
	}
}

func TestAuthenticate_TenantComesFromTheKeyNotTheRequest(t *testing.T) {
	// The isolation boundary. A tenant id the caller supplies is a tenant id
	// the caller can change.
	auth := fakeAuth{"acme-key": {TenantID: "acme", KeyID: "k1", Scope: ScopeQuery}}

	var got Principal
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = PrincipalFrom(r.Context())
	}), RequestID(), Authenticate(auth, ScopeQuery, quietLogger()))

	req := httptest.NewRequest(http.MethodGet, "/v1/costs?tenant_id=globex", nil)
	req.Header.Set("Authorization", "Bearer acme-key")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got.TenantID != "acme" {
		t.Fatalf("TenantID = %q, want acme; a query parameter must never override the key", got.TenantID)
	}
}

func TestAuthenticate_IngestKeyCannotQuery(t *testing.T) {
	auth := fakeAuth{"ingest-key": {TenantID: "acme", KeyID: "k2", Scope: ScopeIngest}}
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler must not run for an out-of-scope key")
	}), RequestID(), Authenticate(auth, ScopeQuery, quietLogger()))

	req := httptest.NewRequest(http.MethodGet, "/v1/costs", nil)
	req.Header.Set("Authorization", "Bearer ingest-key")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestAuthenticate_AdminImpliesEveryScope(t *testing.T) {
	auth := fakeAuth{"admin-key": {TenantID: "acme", Scope: ScopeAdmin}}
	called := false
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }),
		RequestID(), Authenticate(auth, ScopeIngest, quietLogger()))

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if !called {
		t.Error("admin scope must satisfy an ingest requirement")
	}
}

func TestMaxBytes_RejectsOversizedBody(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler must not run for an oversized body")
	}), RequestID(), MaxBytes(16))

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", strings.NewReader(strings.Repeat("x", 1024)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

func TestInternal_DoesNotLeakTheUnderlyingError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/costs", nil)
	Internal(req.Context(), quietLogger(), rec, req,
		errNamed("dial tcp 10.0.3.14:9000: connection refused"))

	p := decodeProblem(t, rec.Result())
	if strings.Contains(p.Detail, "10.0.3.14") {
		t.Errorf("internal topology leaked to the client: %q", p.Detail)
	}
}

func TestInternal_ClientCancellationIsNotAnError(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/costs", nil)
	Internal(req.Context(), quietLogger(), rec, req, context.Canceled)

	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("a hung-up client must not produce a 500: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

type errNamed string

func (e errNamed) Error() string { return string(e) }
