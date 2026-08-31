ALTER TABLE prices DROP CONSTRAINT IF EXISTS prices_no_overlap;
DROP INDEX IF EXISTS prices_lookup_idx;

DELETE FROM prices WHERE tenant_id <> '';
ALTER TABLE prices DROP COLUMN IF EXISTS tenant_id;

ALTER TABLE prices ADD CONSTRAINT prices_no_overlap
    EXCLUDE USING gist (provider WITH =, model WITH =, region WITH =, validity WITH &&);
CREATE INDEX IF NOT EXISTS prices_lookup_idx ON prices (provider, model, region);
