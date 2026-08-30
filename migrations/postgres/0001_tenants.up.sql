-- Control-plane state: who exists, and what may call the API.
--
-- Postgres holds the things that must be transactional and are small.
-- Everything analytical lives in ClickHouse.

CREATE TABLE IF NOT EXISTS tenants (
    id          text PRIMARY KEY,
    name        text        NOT NULL,
    status      text        NOT NULL DEFAULT 'active'
                            CHECK (status IN ('active', 'suspended', 'deleted')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- Only the hash is stored. A support engineer reading this table must not be
-- able to authenticate as a customer, and a leaked backup must not be a set of
-- live credentials.
CREATE TABLE IF NOT EXISTS api_keys (
    id           text PRIMARY KEY,
    tenant_id    text        NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    key_hash     bytea       NOT NULL,
    name         text        NOT NULL DEFAULT '',
    scope        text        NOT NULL DEFAULT 'ingest'
                             CHECK (scope IN ('ingest', 'query', 'admin')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz
);

-- Authentication looks up by hash on every request, so it must be an index
-- lookup and not a scan. Unique because two tenants sharing a key is a
-- cross-tenant data leak, not a conflict to resolve later.
CREATE UNIQUE INDEX IF NOT EXISTS api_keys_key_hash_idx ON api_keys (key_hash);
CREATE INDEX IF NOT EXISTS api_keys_tenant_idx ON api_keys (tenant_id) WHERE revoked_at IS NULL;
