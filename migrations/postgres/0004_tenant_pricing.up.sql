-- Tenant-scoped rate card entries.
--
-- Until now `prices` was one global table. That cannot express the two things
-- customers actually need: a rate for a model only they run (a fine-tune, a
-- self-hosted Llama, an internal gateway), and a negotiated enterprise rate
-- that differs from the published one. Both must apply to one tenant and no
-- other — a price posted by one customer leaking into another's dashboard is
-- a cross-tenant data problem, not a pricing inconvenience.
--
-- Empty string, not NULL, for the global rate card. An exclusion constraint
-- compares with `=`, and NULL is not equal to NULL, so two NULL-tenant rows
-- covering the same instant would not conflict and the overlap guard would
-- quietly stop working for exactly the rows everyone depends on.
ALTER TABLE prices ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT '';

COMMENT ON COLUMN prices.tenant_id IS
  'Owning tenant, or empty string for the published rate card that applies to every tenant. No foreign key: the empty-string sentinel has no tenants row.';

-- Rebuild the overlap guard to include the tenant. Without this, a tenant
-- override and the global row it overrides look like an overlap and the insert
-- is rejected.
ALTER TABLE prices DROP CONSTRAINT IF EXISTS prices_no_overlap;
ALTER TABLE prices ADD CONSTRAINT prices_no_overlap
    EXCLUDE USING gist (
        tenant_id WITH =,
        provider  WITH =,
        model     WITH =,
        region    WITH =,
        validity  WITH &&
    );

DROP INDEX IF EXISTS prices_lookup_idx;
CREATE INDEX IF NOT EXISTS prices_lookup_idx ON prices (tenant_id, provider, model, region);
