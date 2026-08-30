package query

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
)

// Handler is the HTTP surface for the read side.
//
// It parses and validates; it computes nothing. Every number in a response
// came out of ClickHouse, because a handler that does arithmetic is a second
// place for the cost model to live and eventually disagree with the first.
type Handler struct {
	svc *Service
	log *slog.Logger
}

// NewHandler builds the query API handler.
func NewHandler(svc *Service, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{svc: svc, log: log}
}

// Routes registers the query endpoints on a mux.
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/costs/summary", h.summary)
	mux.HandleFunc("GET /v1/costs/timeseries", h.timeseries)
	mux.HandleFunc("GET /v1/costs/breakdown", h.breakdown)
}

// totalsJSON is the wire form of a measure set.
//
// cost_nanos is a string, not a number. JSON numbers are IEEE-754 doubles in
// every browser, which loses integer precision above 2^53 — about $9.0m worth
// of nanodollars. A monthly total for a large enterprise reaches that, and a
// cost platform that silently rounds the biggest customer's bill has failed at
// its one job. cost_usd is provided beside it for display.
type totalsJSON struct {
	Spans            uint64 `json:"spans"`
	InputTokens      uint64 `json:"input_tokens"`
	OutputTokens     uint64 `json:"output_tokens"`
	CacheReadTokens  uint64 `json:"cache_read_tokens"`
	CacheWriteTokens uint64 `json:"cache_write_tokens"`
	CostNanos        string `json:"cost_nanos"`
	CostUSD          string `json:"cost_usd"`
	UnknownSpans     uint64 `json:"unknown_spans"`
}

func toTotalsJSON(t Totals) totalsJSON {
	return totalsJSON{
		Spans:            t.Spans,
		InputTokens:      t.InputTokens,
		OutputTokens:     t.OutputTokens,
		CacheReadTokens:  t.CacheReadTokens,
		CacheWriteTokens: t.CacheWriteTokens,
		CostNanos:        strconv.FormatInt(t.CostNanos, 10),
		CostUSD:          formatUSD(t.CostNanos),
		UnknownSpans:     t.UnknownSpans,
	}
}

// formatUSD renders nanodollars as a fixed-point decimal string without ever
// converting through a float.
func formatUSD(nanos int64) string {
	sign := ""
	if nanos < 0 {
		sign = "-"
		nanos = -nanos
	}
	whole := nanos / 1_000_000_000
	frac := nanos % 1_000_000_000
	s := strconv.FormatInt(frac, 10)
	return sign + strconv.FormatInt(whole, 10) + "." + strings.Repeat("0", 9-len(s)) + s
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) {
	q, err := h.parse(r)
	if err != nil {
		httpx.BadRequest(w, r, err.Error(), nil)
		return
	}

	sum, err := h.svc.Summary(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	writeJSON(w, map[string]any{
		"from":   sum.From.Format(time.RFC3339),
		"to":     sum.To.Format(time.RFC3339),
		"totals": toTotalsJSON(sum.Totals),
	})
}

func (h *Handler) timeseries(w http.ResponseWriter, r *http.Request) {
	q, err := h.parse(r)
	if err != nil {
		httpx.BadRequest(w, r, err.Error(), nil)
		return
	}

	buckets, err := h.svc.Timeseries(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	out := make([]map[string]any, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, map[string]any{
			"start":  b.Start.UTC().Format(time.RFC3339),
			"totals": toTotalsJSON(b.Totals),
		})
	}
	writeJSON(w, map[string]any{
		"granularity": string(q.Granularity),
		"buckets":     out,
	})
}

func (h *Handler) breakdown(w http.ResponseWriter, r *http.Request) {
	q, err := h.parse(r)
	if err != nil {
		httpx.BadRequest(w, r, err.Error(), nil)
		return
	}

	groups, err := h.svc.Breakdown(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		key := make(map[string]string, len(g.Key))
		for dim, v := range g.Key {
			key[string(dim)] = v
		}
		out = append(out, map[string]any{"key": key, "totals": toTotalsJSON(g.Totals)})
	}
	writeJSON(w, map[string]any{"groups": out})
}

// parse builds a Query from the request.
//
// The tenant is read from the authenticated principal and nowhere else. There
// is deliberately no tenant_id parameter to parse: adding one later would be a
// one-line change that quietly removes the isolation boundary, so the
// parameter does not exist.
func (h *Handler) parse(r *http.Request) (Query, error) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		return Query{}, errors.New("unauthenticated")
	}
	v := r.URL.Query()

	q := Query{TenantID: principal.TenantID}

	var err error
	if q.From, err = parseTime(v.Get("from")); err != nil {
		return Query{}, errors.New("'from' must be an RFC 3339 timestamp")
	}
	if q.To, err = parseTime(v.Get("to")); err != nil {
		return Query{}, errors.New("'to' must be an RFC 3339 timestamp")
	}
	if q.Granularity, err = ParseGranularity(v.Get("granularity")); err != nil {
		return Query{}, err
	}

	for _, raw := range multi(v["group_by"]) {
		d, err := ParseDimension(raw)
		if err != nil {
			return Query{}, err
		}
		q.GroupBy = append(q.GroupBy, d)
	}

	q.Filters = Filters{
		Providers:    multi(v["provider"]),
		Models:       multi(v["model"]),
		Operations:   multi(v["operation"]),
		Agents:       multi(v["agent"]),
		Workflows:    multi(v["workflow"]),
		Customers:    multi(v["customer"]),
		Environments: multi(v["environment"]),
		Confidences:  multi(v["confidence"]),
	}

	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return Query{}, errors.New("'limit' must be an integer")
		}
		q.Limit = n
	}
	return q, nil
}

// fail maps domain errors onto status codes. A validation error is the
// caller's to fix and must not be logged as a server fault.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNoTenant), errors.Is(err, ErrBadRange),
		errors.Is(err, ErrRangeTooLarge), errors.Is(err, ErrUnknownDimension),
		errors.Is(err, ErrUnknownGranularity), errors.Is(err, ErrTooManyDimensions):
		httpx.BadRequest(w, r, err.Error(), nil)
	default:
		httpx.Internal(r.Context(), h.log, w, r, err)
	}
}

// multi accepts both repeated parameters and comma-separated values, because
// every HTTP client library disagrees about which one it emits.
func multi(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func parseTime(s string) (time.Time, error) {
	if strings.TrimSpace(s) == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
