package score

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
)

// Handler is the HTTP surface for quality.
//
// Writes and reads are registered separately because they belong on different
// binaries with different scopes: an application posts scores to the enricher
// with an ingest key, and a dashboard reads them from the API server with a
// query key. An ingest key that could read quality data would be the same
// mistake as one that could read cost data.
type Handler struct {
	svc *Service
	log *slog.Logger
}

// NewHandler builds the quality handler.
func NewHandler(svc *Service, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{svc: svc, log: log}
}

// IngestRoutes registers the write endpoints. Mount behind an ingest scope.
func (h *Handler) IngestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/scores", h.record)
}

// QueryRoutes registers the read endpoints. Mount behind a query scope.
func (h *Handler) QueryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/quality/breakdown", h.breakdown)
	mux.HandleFunc("GET /v1/quality/names", h.names)
}

type scoreRequest struct {
	TraceID  string   `json:"trace_id"`
	SpanID   string   `json:"span_id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Value    *float64 `json:"value"`
	Category string   `json:"category"`
	Source   string   `json:"source"`
	Comment  string   `json:"comment"`

	ObservedAt string `json:"observed_at"`
}

type recordRequest struct {
	Scores []scoreRequest `json:"scores"`
}

func (h *Handler) record(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		httpx.Unauthorized(w, r, "This endpoint requires an ingest API key.")
		return
	}

	var req recordRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpx.BadRequest(w, r, "The request body is not valid JSON for a score batch: "+err.Error(), nil)
		return
	}

	scores := make([]Score, 0, len(req.Scores))
	for i := range req.Scores {
		in := req.Scores[i]
		kind, err := ParseKind(in.Kind)
		if err != nil {
			httpx.BadRequest(w, r, err.Error(), map[string]string{
				"scores[" + strconv.Itoa(i) + "].kind": in.Kind,
			})
			return
		}

		observedAt, err := parseTime(in.ObservedAt)
		if err != nil {
			httpx.BadRequest(w, r, "'observed_at' must be an RFC 3339 timestamp.", nil)
			return
		}

		sc := Score{
			TraceID:    in.TraceID,
			SpanID:     in.SpanID,
			Name:       in.Name,
			Kind:       kind,
			Category:   in.Category,
			Source:     ParseSource(in.Source),
			Comment:    in.Comment,
			ObservedAt: observedAt,
		}
		if in.Value != nil {
			sc.Value = *in.Value
		}
		scores = append(scores, sc)
	}

	accepted, rejected, err := h.svc.Record(r.Context(), principal.TenantID, scores)
	if err != nil {
		if errors.Is(err, ErrBatchTooLarge) {
			httpx.BadRequest(w, r, err.Error(), nil)
			return
		}
		httpx.Internal(r.Context(), h.log, w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]int{"accepted": accepted, "rejected": rejected})
}

func (h *Handler) breakdown(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		httpx.Unauthorized(w, r, "This endpoint requires a query API key.")
		return
	}
	v := r.URL.Query()

	from, err := parseTime(v.Get("from"))
	if err != nil {
		httpx.BadRequest(w, r, "'from' must be an RFC 3339 timestamp.", nil)
		return
	}
	to, err := parseTime(v.Get("to"))
	if err != nil {
		httpx.BadRequest(w, r, "'to' must be an RFC 3339 timestamp.", nil)
		return
	}

	q := Query{TenantID: principal.TenantID, Name: v.Get("name"), From: from, To: to}
	if raw := v.Get("group_by"); raw != "" {
		dim, err := ParseDimension(raw)
		if err != nil {
			httpx.BadRequest(w, r, err.Error(), nil)
			return
		}
		q.Dimension = dim
	}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			httpx.BadRequest(w, r, "'limit' must be an integer.", nil)
			return
		}
		q.Limit = n
	}

	groups, err := h.svc.Quality(r.Context(), q)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		row := map[string]any{
			"key":           g.Key,
			"scored_spans":  g.ScoredSpans,
			"mean_score":    g.MeanScore,
			"min_score":     g.MinScore,
			"max_score":     g.MaxScore,
			"cost_nanos":    strconv.FormatInt(g.CostNanos, 10),
			"cost_usd":      formatUSD(g.CostNanos),
			"input_tokens":  g.InputTokens,
			"output_tokens": g.OutputTokens,
		}
		// Omitted rather than sent as zero or infinity when the mean is not
		// positive: cost per point is then a question the data cannot answer,
		// and a number invites someone to sort by it.
		if perPoint, ok := g.CostPerPoint(); ok {
			row["cost_per_point_nanos"] = strconv.FormatInt(perPoint, 10)
			row["cost_per_point_usd"] = formatUSD(perPoint)
		}
		out = append(out, row)
	}

	writeJSON(w, map[string]any{
		"name":     q.Name,
		"group_by": string(q.Dimension),
		"groups":   out,
	})
}

func (h *Handler) names(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		httpx.Unauthorized(w, r, "This endpoint requires a query API key.")
		return
	}

	from, _ := parseTime(r.URL.Query().Get("from"))
	to, _ := parseTime(r.URL.Query().Get("to"))

	names, err := h.svc.Names(r.Context(), principal.TenantID, from, to)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]any{
			"name": n.Name,
			"kind": string(n.Kind),
			// Stated explicitly rather than left for the caller to infer from
			// the kind: a client that guesses wrong renders the mean of a set
			// of labels as a percentage and reports it as a quality score.
			"averageable": n.Averageable(),
		})
	}
	writeJSON(w, map[string]any{"names": out})
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNoTenant), errors.Is(err, ErrNoName), errors.Is(err, ErrBadRange),
		errors.Is(err, ErrRangeTooLarge), errors.Is(err, ErrBadDimension):
		httpx.BadRequest(w, r, err.Error(), nil)
	default:
		httpx.Internal(r.Context(), h.log, w, r, err)
	}
}

// formatUSD renders nanodollars as a fixed-point decimal without a float.
func formatUSD(nanos int64) string {
	sign := ""
	if nanos < 0 {
		sign, nanos = "-", -nanos
	}
	whole := nanos / 1_000_000_000
	frac := nanos % 1_000_000_000
	fs := strconv.FormatInt(frac, 10)
	return sign + strconv.FormatInt(whole, 10) + "." + repeatZero(9-len(fs)) + fs
}

func repeatZero(n int) string {
	if n <= 0 {
		return ""
	}
	return "000000000"[:n]
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
