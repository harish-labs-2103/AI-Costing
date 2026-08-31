package ratecard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
)

// Handler is the HTTP surface for managing the rate card.
type Handler struct {
	svc *Service
	log *slog.Logger
}

// NewHandler builds the rate card admin handler.
func NewHandler(svc *Service, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}
	return &Handler{svc: svc, log: log}
}

// Routes registers the rate card endpoints.
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/pricing", h.create)
	mux.HandleFunc("GET /v1/pricing", h.list)
}

type priceRequest struct {
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Region   string            `json:"region"`
	Rates    map[string]string `json:"rates_usd_per_million"`

	EffectiveFrom string `json:"effective_from"`
	EffectiveTo   string `json:"effective_to"`
	Source        string `json:"source"`
}

type priceResponse struct {
	ID       string            `json:"id"`
	TenantID string            `json:"tenant_id"`
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Region   string            `json:"region,omitempty"`
	Rates    map[string]string `json:"rates_usd_per_million"`
	Currency string            `json:"currency"`

	EffectiveFrom string `json:"effective_from"`
	EffectiveTo   string `json:"effective_to,omitempty"`
	Source        string `json:"source,omitempty"`

	// Scope tells an operator at a glance whether they are looking at their
	// own override or the published rate it shadows.
	Scope string `json:"scope"`
}

func toResponse(p pricing.Price) priceResponse {
	rates := make(map[string]string, len(p.Rates))
	for class, rate := range p.Rates {
		rates[string(class)] = rate.FormatUSDPerMillion()
	}

	scope := "published"
	if p.Key.TenantID != "" {
		scope = "tenant"
	}

	out := priceResponse{
		ID:            p.ID,
		TenantID:      p.Key.TenantID,
		Provider:      string(p.Key.Provider),
		Model:         p.Key.Model,
		Region:        p.Key.Region,
		Rates:         rates,
		Currency:      p.Currency,
		EffectiveFrom: p.EffectiveFrom.UTC().Format(time.RFC3339),
		Source:        p.Source,
		Scope:         scope,
	}
	if !p.EffectiveTo.IsZero() {
		out.EffectiveTo = p.EffectiveTo.UTC().Format(time.RFC3339)
	}
	return out
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		httpx.Unauthorized(w, r, "This endpoint requires an admin API key.")
		return
	}

	var req priceRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpx.BadRequest(w, r, "The request body is not valid JSON for a price: "+err.Error(), nil)
		return
	}

	from, err := parseTime(req.EffectiveFrom)
	if err != nil {
		httpx.BadRequest(w, r, "'effective_from' must be an RFC 3339 timestamp.", nil)
		return
	}
	to, err := parseTime(req.EffectiveTo)
	if err != nil {
		httpx.BadRequest(w, r, "'effective_to' must be an RFC 3339 timestamp.", nil)
		return
	}

	// The tenant comes from the key. There is no tenant field on the request
	// body to override, and adding one would let a caller reprice another
	// customer's spend.
	price, err := h.svc.Create(r.Context(), principal.TenantID, NewPrice{
		Provider:      req.Provider,
		Model:         req.Model,
		Region:        req.Region,
		Rates:         req.Rates,
		EffectiveFrom: from,
		EffectiveTo:   to,
		Source:        req.Source,
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(toResponse(price))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	principal, ok := httpx.PrincipalFrom(r.Context())
	if !ok {
		httpx.Unauthorized(w, r, "This endpoint requires an admin API key.")
		return
	}

	prices, err := h.svc.List(r.Context(), principal.TenantID)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	out := make([]priceResponse, 0, len(prices))
	for i := range prices {
		out = append(out, toResponse(prices[i]))
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"prices": out})
}

// fail maps domain errors onto status codes. Everything a caller can fix is a
// 400; an overlap is a 409 because the request was well-formed and the
// conflict is with state.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, pricing.ErrOverlappingPrices):
		httpx.WriteProblem(w, r, httpx.Problem{
			Type:   httpx.TypeValidation,
			Title:  "Overlapping price period",
			Status: http.StatusConflict,
			Detail: "A price already covers part of that period for this model. " +
				"Close the existing period first, or start the new one after it.",
		})
	case errors.Is(err, ErrNoProvider), errors.Is(err, ErrNoModel), errors.Is(err, ErrNoRates),
		errors.Is(err, ErrBackdated), errors.Is(err, pricing.ErrBadRate),
		errors.Is(err, pricing.ErrNoRates), errors.Is(err, pricing.ErrNegativeRate),
		errors.Is(err, pricing.ErrBadEffectivity), errors.Is(err, pricing.ErrUnsupportedCurrency):
		httpx.BadRequest(w, r, err.Error(), nil)
	default:
		httpx.Internal(r.Context(), h.log, w, r, err)
	}
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}
