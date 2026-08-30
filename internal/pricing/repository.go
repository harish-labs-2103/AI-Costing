package pricing

import "context"

// Repository is the pricing store as this package needs it.
//
// The interface is declared here, with the consumer, and implemented in
// internal/storage/postgres. That direction is what lets the domain be tested
// against a slice of prices with no database, and what would let the rate card
// move to a file or a vendor API without any domain code changing.
//
// One method. The rate card is small — a few thousand rows — so the resolver
// holds the whole thing in memory and re-reads it on a TTL rather than issuing
// a query per span. A per-span lookup would put Postgres on the enrichment hot
// path for data that changes a few times a month.
type Repository interface {
	// ListPrices returns the complete rate card, all effective periods
	// included. Historical rows are required: replaying a span from six
	// months ago must resolve the price that was active then.
	ListPrices(ctx context.Context) ([]Price, error)
}

// RepositoryFunc adapts a function to Repository, for tests and for seeding
// from static fixtures.
type RepositoryFunc func(ctx context.Context) ([]Price, error)

// ListPrices calls f.
func (f RepositoryFunc) ListPrices(ctx context.Context) ([]Price, error) { return f(ctx) }
