-- The rate card. Effective-dated, append-only in practice.
--
-- A price is never UPDATEd when a provider changes their published rate: the
-- current row is closed with an effective_to and a new row opens. Mutating in
-- place would silently rewrite the cost of every span already invoiced, and
-- the recomputed total would no longer match the PDF the customer paid.

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE IF NOT EXISTS prices (
    id              text PRIMARY KEY,
    provider        text        NOT NULL,
    model           text        NOT NULL,
    region          text        NOT NULL DEFAULT '',
    currency        text        NOT NULL DEFAULT 'USD' CHECK (currency = 'USD'),

    -- Nanodollars per 1,000,000 tokens, keyed by token class:
    --   {"input": 2500000000, "output": 10000000000, "cache_read": 1250000000}
    -- Integers, because the whole system refuses to do money in floats.
    rates           jsonb       NOT NULL CHECK (jsonb_typeof(rates) = 'object'),

    effective_from  timestamptz NOT NULL,
    effective_to    timestamptz,

    -- Where this rate came from. A disputed line item has to be traceable to a
    -- published page or a signed contract months after the fact.
    source          text        NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT prices_period_valid CHECK (effective_to IS NULL OR effective_to > effective_from),
    CONSTRAINT prices_has_input_rate CHECK (rates ? 'input'),

    validity        tstzrange GENERATED ALWAYS AS
                    (tstzrange(effective_from, effective_to, '[)')) STORED
);

-- Two rows covering the same instant for the same model would make pricing
-- non-deterministic. The database refuses it rather than trusting every future
-- admin path to check.
ALTER TABLE prices DROP CONSTRAINT IF EXISTS prices_no_overlap;
ALTER TABLE prices ADD CONSTRAINT prices_no_overlap
    EXCLUDE USING gist (
        provider WITH =,
        model    WITH =,
        region   WITH =,
        validity WITH &&
    );

CREATE INDEX IF NOT EXISTS prices_lookup_idx ON prices (provider, model, region);
