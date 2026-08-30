# Architecture — MVP

Five components, one synchronous path.

```
  customer application
        │
        │  OpenTelemetry spans (gen_ai.* semantic conventions)
        ▼
  ┌─────────────┐
  │  aicost SDK │  normalises usage, attaches attribution, redacts, buffers
  └─────────────┘
        │  OTLP/HTTP
        ▼
  ┌───────────────┐   (or the customer's own OTel Collector)
  │   collector   │
  └───────────────┘
        │  OTLP/HTTP  +  ingest API key
        ▼
  ┌───────────────────────────────────────────────┐
  │  enricher                                     │
  │    receiver → attribution → pricing → cost    │
  │              bounded queue → batch write      │
  └───────────────────────────────────────────────┘
        │                              ▲
        │ enriched spans               │ rate card, refreshed on a TTL
        ▼                              │
  ┌──────────────┐              ┌──────────────┐
  │  ClickHouse  │              │  Postgres    │
  │  spans       │              │  prices      │
  │  spans_hourly│              │  tenants     │
  └──────────────┘              │  api_keys    │
        ▲                       └──────────────┘
        │ aggregate queries            ▲
  ┌───────────┐                        │
  │ apiserver │────────────────────────┘  authentication
  └───────────┘
        │  JSON, RFC 7807 errors
        ▼
  ┌───────────┐
  │ dashboard │
  └───────────┘
```

## The path a span takes

1. **SDK.** Wraps the provider client. On completion it reads the usage object,
   normalises it (see below), attaches attribution from `contextvars`, applies
   redaction, and hands the span to a bounded buffer. Nothing blocks the
   customer's request.

2. **Intake.** `POST /v1/traces`, OTLP protobuf or JSON, gzip optional. The
   tenant is taken from the API key and written over anything in the payload.
   Non-GenAI spans are counted and ignored.

3. **Attribution.** Tenant, agent, workflow, run, customer and environment are
   read from the span's attributes, with fallbacks for the spellings that
   third-party instrumentation uses. A span with no tenant is rejected; a span
   missing a workflow rolls up without one rather than into a placeholder
   bucket.

4. **Pricing.** The rate card lives in memory, refreshed from Postgres on a
   TTL. Resolution is by `(provider, response model, region)` at the span's own
   timestamp — never wall clock, never the request model. Regional rates win
   over global ones; a Bedrock inference profile prefix is normalised away.

5. **Cost.** A pure function of usage and price. No I/O, no clock, no context.
   Integer nanodollars throughout.

6. **Write.** Enriched records go to a bounded queue and are written to
   ClickHouse in batches. When the queue is full the intake returns 503 with a
   `Retry-After` so the collector retries, rather than accepting spans it
   cannot store.

7. **Read.** Aggregates only. Hourly and coarser queries are answered from a
   materialised rollup; anything finer reads the raw table.

## The decisions that carry the product

**Usage normalisation is per provider and it is the whole ballgame.** OpenAI's
`prompt_tokens` *includes* cached tokens; Anthropic's `input_tokens` *excludes*
them. Both are normalised to "uncached input" so the calculator has no provider
conditionals. Reasoning tokens sit inside `output_tokens` and are never added
again. `internal/span/usage.go` carries the rules; `internal/cost/testdata/`
carries the proof.

**Streaming is where cost data is lost.** OpenAI reports no usage at all for a
streaming call unless `stream_options.include_usage` was set — and streaming is
the production default. Those calls are recorded as **unknown**, never as zero.
`UsageSource` (`reported` / `estimated` / `absent`) exists so that "we don't
know" survives all the way to the dashboard, where it is displayed beside every
total as `unknown_spans`.

**Money is an integer.** Nanodollars, `int64`, from the calculator through
ClickHouse to a JSON *string* on the wire. JSON numbers are doubles in a
browser and lose precision past 2^53 — about $9,007,199, which a large tenant's
monthly total reaches.

**The tenant comes from the key.** Never from a payload, a query parameter or a
header. That is the entire isolation boundary, and it is asserted in
`internal/httpx`, in the receiver, and again in the integration suite.

**A number we cannot defend is worse than a gap.** No price for a model means
`ErrPriceNotFound` and a stored span with unknown cost — not a guess from a
similar model. The span keeps its token counts so it can be repriced once the
rate card is corrected.

## Storage shape

`spans` is a `MergeTree`, partitioned by month, ordered by
`(tenant_id, occurred_at, trace_id, span_id)`. Tenant leads because every read
is tenant-scoped; time is second because every read is a range.

`spans_hourly` is a `SummingMergeTree` fed by a materialised view.
`cost_confidence` is part of its key, not a measure: exact and unknown spend
must never merge into one number.

Idempotent writes (`ReplacingMergeTree`) are deliberately *not* in the MVP.
The synchronous path has no retry that could duplicate a row; the moment a
stream boundary is introduced, that changes, and it is the first production
migration.

## What is deliberately absent

The gateway, Kafka, the reconciler, the replay job, the optimiser and BYOC.
Each is real work with a real reason, and none of them makes the first
customer's dashboard correct. The build order in the repository structure
document says why the domain packages come first: once the cost calculator
depends on a database connection it stops being auditable, and cost
auditability is the product.
