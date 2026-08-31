package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/span"
)

// PriceRepository implements pricing.Repository.
//
// The interface is declared in internal/pricing, with its consumer. This type
// exists to satisfy it and holds no pricing rules of its own: effective-dating
// logic lives in the domain, where it can be tested without a database.
type PriceRepository struct {
	client *Client
}

// NewPriceRepository returns the pricing store.
func NewPriceRepository(c *Client) *PriceRepository { return &PriceRepository{client: c} }

const selectPrices = `
	SELECT id, tenant_id, provider, model, region, currency, rates,
	       effective_from, effective_to, source
	FROM prices
	ORDER BY tenant_id, provider, model, region, effective_from DESC`

// ListPrices returns the whole rate card, historical rows included.
//
// All of it, every refresh. The table holds thousands of rows at most, and a
// full reload is the only way the in-process snapshot can be trusted to be a
// consistent view — an incremental "changed since" load would apply a price
// correction to some spans and not others depending on refresh timing.
func (r *PriceRepository) ListPrices(ctx context.Context) ([]pricing.Price, error) {
	rows, err := r.client.pool.Query(ctx, selectPrices)
	if err != nil {
		return nil, fmt.Errorf("postgres: list prices: %w", err)
	}
	defer rows.Close()

	var out []pricing.Price
	for rows.Next() {
		var (
			p           pricing.Price
			tenantID    string
			provider    string
			model       string
			region      string
			rawRates    []byte
			effectiveTo *time.Time
		)
		if err := rows.Scan(&p.ID, &tenantID, &provider, &model, &region, &p.Currency,
			&rawRates, &p.EffectiveFrom, &effectiveTo, &p.Source); err != nil {
			return nil, fmt.Errorf("postgres: scan price: %w", err)
		}

		rates, err := decodeRates(rawRates)
		if err != nil {
			return nil, fmt.Errorf("postgres: price %s: %w", p.ID, err)
		}

		p.Key = pricing.Key{
			TenantID: tenantID,
			Provider: span.Provider(provider),
			Model:    model,
			Region:   region,
		}.Normalise()
		p.Rates = rates
		if effectiveTo != nil {
			p.EffectiveTo = *effectiveTo
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: list prices: %w", err)
	}
	return out, nil
}

// decodeRates reads the jsonb rate map.
//
// Values are integers — nanodollars per million tokens — and are decoded as
// integers. Decoding into float64 here, the default for encoding/json, would
// undo the whole point of storing them as integers the moment a rate had more
// than fifteen significant digits.
func decodeRates(raw []byte) (map[pricing.TokenClass]pricing.Rate, error) {
	var m map[string]json.Number
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode rates: %w", err)
	}
	if len(m) == 0 {
		return nil, pricing.ErrNoRates
	}

	out := make(map[pricing.TokenClass]pricing.Rate, len(m))
	for class, num := range m {
		v, err := num.Int64()
		if err != nil {
			return nil, fmt.Errorf("rate %q is not an integer number of nanodollars: %w", class, err)
		}
		out[pricing.TokenClass(class)] = pricing.Rate(v)
	}
	return out, nil
}

// compile-time proof that this satisfies the domain's contract.
var _ pricing.Repository = (*PriceRepository)(nil)

// CreatePrice opens a new effective period, closing the one it supersedes.
//
// A price change is two statements that must both happen or neither: close the
// currently open period at the instant the new one begins, then insert. Run
// separately, a crash between them leaves either a gap where nothing is priced
// or an overlap the database refuses — and the second is only caught because
// the exclusion constraint exists.
//
// Closing at exactly the new EffectiveFrom is what makes the half-open
// intervals meet without overlapping: [old, new) then [new, ∞).
func (r *PriceRepository) CreatePrice(ctx context.Context, p pricing.Price) error {
	if err := p.Validate(); err != nil {
		return err
	}

	rates := make(map[string]int64, len(p.Rates))
	for class, rate := range p.Rates {
		rates[string(class)] = int64(rate)
	}
	encoded, err := json.Marshal(rates)
	if err != nil {
		return fmt.Errorf("postgres: encode rates: %w", err)
	}

	tx, err := r.client.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin price change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Close any period that is still open and would otherwise overlap. Scoped
	// to the exact key, so a tenant override never closes the published row it
	// shadows.
	if _, err := tx.Exec(ctx, `
		UPDATE prices
		   SET effective_to = $5
		 WHERE tenant_id = $1 AND provider = $2 AND model = $3 AND region = $4
		   AND effective_to IS NULL
		   AND effective_from < $5`,
		p.Key.TenantID, string(p.Key.Provider), p.Key.Model, p.Key.Region, p.EffectiveFrom,
	); err != nil {
		return fmt.Errorf("postgres: close the superseded period: %w", err)
	}

	var effectiveTo *time.Time
	if !p.EffectiveTo.IsZero() {
		effectiveTo = &p.EffectiveTo
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO prices (id, tenant_id, provider, model, region, currency, rates,
		                    effective_from, effective_to, source)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		p.ID, p.Key.TenantID, string(p.Key.Provider), p.Key.Model, p.Key.Region,
		p.Currency, encoded, p.EffectiveFrom, effectiveTo, p.Source,
	); err != nil {
		if isOverlap(err) {
			return fmt.Errorf("%w: %s", pricing.ErrOverlappingPrices, p.Key)
		}
		return fmt.Errorf("postgres: insert price: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit price change: %w", err)
	}
	return nil
}

// isOverlap reports whether err is the exclusion constraint refusing two
// periods that cover the same instant.
func isOverlap(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	// 23P01 exclusion_violation
	return pgErr.Code == "23P01" || pgErr.ConstraintName == "prices_no_overlap"
}

// ListPricesForTenant returns the tenant's own overrides and the published
// rows, so an operator can see what is shadowing what.
func (r *PriceRepository) ListPricesForTenant(ctx context.Context, tenantID string) ([]pricing.Price, error) {
	all, err := r.ListPrices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pricing.Price, 0, len(all))
	for i := range all {
		if all[i].Key.TenantID == "" || all[i].Key.TenantID == tenantID {
			out = append(out, all[i])
		}
	}
	return out, nil
}
