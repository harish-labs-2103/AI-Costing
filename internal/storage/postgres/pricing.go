package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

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
	SELECT id, provider, model, region, currency, rates, effective_from, effective_to, source
	FROM prices
	ORDER BY provider, model, region, effective_from DESC`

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
			provider    string
			model       string
			region      string
			rawRates    []byte
			effectiveTo *time.Time
		)
		if err := rows.Scan(&p.ID, &provider, &model, &region, &p.Currency,
			&rawRates, &p.EffectiveFrom, &effectiveTo, &p.Source); err != nil {
			return nil, fmt.Errorf("postgres: scan price: %w", err)
		}

		rates, err := decodeRates(rawRates)
		if err != nil {
			return nil, fmt.Errorf("postgres: price %s: %w", p.ID, err)
		}

		p.Key = pricing.Key{Provider: span.Provider(provider), Model: model, Region: region}.Normalise()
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
