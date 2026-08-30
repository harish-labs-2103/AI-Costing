-- Enriched spans: one row per model invocation, priced and attributed.
--
-- ORDER BY leads with tenant_id because every read path is tenant-scoped and
-- no query may ever scan across tenants. occurred_at second gives the time
-- range pruning that every dashboard query needs.
--
-- Cost is stored in nanodollars as an integer. A Float64 column here would
-- make a sum over a month's spans non-associative, so two dashboards with
-- different filters could disagree about the same total.
CREATE TABLE IF NOT EXISTS spans
(
    tenant_id           LowCardinality(String),
    occurred_at         DateTime64(3, 'UTC'),

    trace_id            String,
    span_id             String,
    parent_span_id      String,
    name                String,

    provider            LowCardinality(String),
    operation           LowCardinality(String),
    request_model       LowCardinality(String),
    response_model      LowCardinality(String),
    region              LowCardinality(String),
    streaming           UInt8,
    status              LowCardinality(String),
    duration_ms         UInt32,

    input_tokens        UInt64,
    output_tokens       UInt64,
    cache_read_tokens   UInt64,
    cache_write_tokens  UInt64,
    reasoning_tokens    UInt64,
    usage_source        LowCardinality(String),

    cost_input_nanos      Int64,
    cost_output_nanos     Int64,
    cost_cache_read_nanos Int64,
    cost_cache_write_nanos Int64,
    cost_total_nanos      Int64,
    cost_confidence       LowCardinality(String),
    price_id              LowCardinality(String),
    price_source          String,
    unpriced_classes      Array(LowCardinality(String)),

    -- Attribution. agent/workflow/environment are bounded sets per tenant, so
    -- LowCardinality pays off. customer_id, run_id and user_id are not bounded
    -- and must stay plain String; LowCardinality on a high-cardinality column
    -- makes the dictionary bigger than the data.
    agent_id            LowCardinality(String),
    workflow_id         LowCardinality(String),
    environment         LowCardinality(String),
    feature             LowCardinality(String),
    customer_id         String,
    run_id              String,
    user_id             String,
    labels              Map(LowCardinality(String), String),

    attributes          Map(String, String),

    enriched_at         DateTime64(3, 'UTC'),
    rate_card_age_ms    UInt32,
    schema_version      UInt16,

    INDEX idx_response_model response_model TYPE set(0) GRANULARITY 4,
    INDEX idx_customer_id customer_id TYPE bloom_filter(0.01) GRANULARITY 4
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, occurred_at, trace_id, span_id)
SETTINGS index_granularity = 8192;
