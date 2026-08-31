-- Quality scores: named measurements attached to a span or a run.
--
-- Its own table, not columns on `spans`, because a score arrives after the
-- thing it measures. A judge runs seconds later, a human rates minutes later,
-- a regression suite runs overnight — and MergeTree does not update rows. The
-- join happens at read time.
--
-- ReplacingMergeTree, unlike `spans`. Re-running a judge over the same span
-- must correct the verdict rather than add a second one: two rows for the same
-- (trace, span, name) would both land in the average and quietly halve it.
-- The version column is observed_at, so the most recent judgement wins.
CREATE TABLE IF NOT EXISTS scores
(
    tenant_id    LowCardinality(String),
    observed_at  DateTime64(3, 'UTC'),

    trace_id     String,
    -- Empty when the score is about a whole run rather than one call. A human
    -- rating a five-step agent outcome cannot name the span they judged.
    span_id      String,

    name         LowCardinality(String),
    kind         LowCardinality(String),

    -- value carries numeric and boolean scores; boolean uses 1/0 so that an
    -- average over a set is its pass rate. category carries the label for
    -- categorical scores, where an average would be meaningless.
    value        Float64,
    category     LowCardinality(String),

    -- A human verdict, an LLM judge and a regex are not equally trustworthy,
    -- and a number that mixes them without saying so is not defensible.
    source       LowCardinality(String),
    comment      String,

    ingested_at  DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(observed_at)
PARTITION BY toYYYYMM(observed_at)
ORDER BY (tenant_id, trace_id, span_id, name);
