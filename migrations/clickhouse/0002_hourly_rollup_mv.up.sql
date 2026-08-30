-- Hourly rollup.
--
-- Dashboards ask "spend by model this month" far more often than they ask
-- about an individual span, and answering that from the raw table scans
-- billions of rows to return twenty. The rollup is the read path; the raw
-- table is for drill-down and for replay.
--
-- SummingMergeTree, not AggregatingMergeTree: every measure here is a plain
-- additive sum, and Summing keeps the merge cheap and the SELECT readable.
-- The moment a percentile is needed, that becomes a separate view rather than
-- a change to this one.
CREATE TABLE IF NOT EXISTS spans_hourly
(
    tenant_id           LowCardinality(String),
    hour                DateTime('UTC'),

    provider            LowCardinality(String),
    response_model      LowCardinality(String),
    operation           LowCardinality(String),
    agent_id            LowCardinality(String),
    workflow_id         LowCardinality(String),
    environment         LowCardinality(String),
    customer_id         String,

    -- Confidence is part of the key, not a measure. Exact and unknown spend
    -- must never merge into one number: a total that quietly mixes them is
    -- exactly the figure a customer cannot reconcile against their invoice.
    cost_confidence     LowCardinality(String),

    spans               UInt64,
    input_tokens        UInt64,
    output_tokens       UInt64,
    cache_read_tokens   UInt64,
    cache_write_tokens  UInt64,
    cost_total_nanos    Int64
)
ENGINE = SummingMergeTree
PARTITION BY toYYYYMM(hour)
ORDER BY (tenant_id, hour, provider, response_model, operation,
          agent_id, workflow_id, environment, customer_id, cost_confidence);

CREATE MATERIALIZED VIEW IF NOT EXISTS spans_hourly_mv TO spans_hourly AS
SELECT
    tenant_id,
    toStartOfHour(occurred_at)          AS hour,
    provider,
    response_model,
    operation,
    agent_id,
    workflow_id,
    environment,
    customer_id,
    cost_confidence,
    count()                             AS spans,
    sum(input_tokens)                   AS input_tokens,
    sum(output_tokens)                  AS output_tokens,
    sum(cache_read_tokens)              AS cache_read_tokens,
    sum(cache_write_tokens)             AS cache_write_tokens,
    sum(cost_total_nanos)               AS cost_total_nanos
FROM spans
GROUP BY tenant_id, hour, provider, response_model, operation,
         agent_id, workflow_id, environment, customer_id, cost_confidence;
