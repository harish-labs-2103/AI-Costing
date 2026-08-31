# AI Cost Intelligence Platform

Where your AI spend actually goes — per model, per agent, per workflow, per end
customer.

This repository holds the **MVP**: five components, one synchronous path. A
span arrives over OTLP, is attributed to a tenant and an agent, priced against
the rate card that was in force when the call happened, and stored so that an
aggregate query can answer it in milliseconds.

```bash
make dev     # whole stack: ClickHouse, Postgres, both services, collector, dashboard
make seed    # a few dozen spans
open http://localhost:13000
```

---

## What it does

```
application ──SDK──▶ OTLP ──▶ enricher ──▶ ClickHouse ──▶ apiserver ──▶ dashboard
                                  │
                            Postgres (rate card, tenants, keys)
```

The [architecture note](docs/architecture.md) has the full path and the
decisions behind it.

## Layout

| Path | What lives there |
|---|---|
| `api/` | Hand-written contracts. OpenAPI for the query API, protobuf for the internal span envelope. Source of truth — code is generated *from* these, never the reverse. |
| `cmd/` | One directory per binary. `main.go` is wiring only. |
| `internal/span` | The core domain type, and provider usage parsing. |
| `internal/pricing` | Effective-dated rate card, resolver, in-process cache. |
| `internal/cost` | `Calculate(span, price) → money`. Pure function, no I/O. |
| `internal/attribution` | Tenant, agent, workflow, customer; rollup rules. |
| `internal/enricher` | OTLP intake, orchestration, batching, back pressure. |
| `internal/query` | Read side. Aggregates only. |
| `internal/storage` | ClickHouse and Postgres. Hand-written SQL. |
| `migrations/` | Embedded schema for both stores, up and down. |
| `sdk/python/` | The customer-facing SDK. Released independently. |
| `web/` | Next.js dashboard. Server components only. |
| `docs/adr/` | Why things are the way they are. |

## The four decisions that matter

**Cost calculation is a pure function.** `internal/cost/calculator.go` takes a
span and a price and returns money. No database, no clock, no context. It is
the single most audited piece of code here — the thing that decides whether the
dashboard matches the invoice — and it is tested against recorded provider
payloads in `internal/cost/testdata/` with nothing else running. The moment it
needs a connection to answer a question, nobody can prove it is right.

**Money is an integer.** Nanodollars, `int64`, from the calculator through
ClickHouse to a JSON *string* on the wire. Never a float, and never a JSON
number: browsers parse those as doubles and lose precision past 2^53 — about
$9,007,199, which a large tenant's monthly total reaches.

**Unknown is not zero.** OpenAI reports no token counts for a streaming call
unless `stream_options.include_usage` was set, and streaming is the production
default. Those calls are stored with confidence `unknown` and surfaced beside
every total as `unknown_spans`. A model with no rate card entry is
`ErrPriceNotFound` and a stored span, never a guess from a similar model. A
number this system cannot defend is worse than a visible gap.

**The tenant comes from the API key.** Never from a payload, a query parameter
or a header. There is deliberately no `tenant_id` parameter to parse on the
query API — adding one later would be a one-line change that removes the
isolation boundary, so the parameter does not exist.

## Provider quirks, in one place

`internal/span/usage.go` normalises every provider onto one shape, so the
calculator has no provider conditionals:

| | OpenAI | Anthropic | Bedrock |
|---|---|---|---|
| Input tokens | `prompt_tokens` **includes** cached | `input_tokens` **excludes** cached | excludes cached, camelCase |
| Streaming usage | absent unless `include_usage` | `message_start` + `message_delta` | trailing `metadata` event |
| Reasoning | inside `completion_tokens` | — | — |

Each of these has cost someone real money somewhere. Each has a fixture.

## Bringing your own models and your own quality signal

**Any model, priced your way.** A model this platform has no rate for — a
fine-tune, a self-hosted Llama, an internal gateway — is still stored with its
tokens, and you publish its rate yourself:

```bash
curl -X POST http://localhost:18081/v1/pricing \
  -H "Authorization: Bearer $ADMIN_KEY" -H "Content-Type: application/json" \
  -d '{"provider":"acme-internal","model":"llama-3-70b-finetuned",
       "rates_usd_per_million":{"input":"0.35","output":"0.90"},
       "source":"internal GPU cost model v3"}'
```

Rates are decimal **strings**: `"0.075"` through a float is 74999999.99999999
nanodollars, and the number you type has to be the number on the invoice.
A price you publish applies to your tenant and shadows the published rate card;
it is never visible to anyone else.

**Quality beside cost.** Two shapes, because evaluation is sometimes
synchronous and usually is not:

```python
# in-request: a check that already knows its verdict
aicost.score("schema_valid", is_valid(answer), source=aicost.HEURISTIC)

# afterwards: a judge, a human, a nightly suite
aicost.record([
    aicost.Score(trace_id=t, span_id=s, name="helpfulness", value=0.82, source=aicost.MODEL),
    aicost.Score(trace_id=t, name="user_rating", value=5, source=aicost.HUMAN),  # a whole run
])
```

Then ask the question a model switch actually turns on:

```
GET /v1/quality/breakdown?name=helpfulness&group_by=model

  model                    scored   mean        cost   $ / quality point
  gpt-4o-mini-2024-07-18       20  0.718 $  0.007132        $0.00049664
  claude-sonnet-4-20250514     33  0.879 $  0.472857        $0.01630822
  gpt-4o-2024-08-06            20  0.853 $  0.364899        $0.02137786
```

Scores live in their own table because they arrive *after* the span — an
analytical store does not update rows. Re-running a judge corrects its verdict
rather than adding a second one that would drag the average.

**No SDK required.** Everything above is reachable over plain OTLP and HTTP.
The SDK is a convenience.

## Working here

```bash
make test              # unit tests, race detector on. No Docker needed.
make test-integration  # Testcontainers: real ClickHouse and Postgres.
make sdk-test          # Python SDK, including the wire-format compat suite.
make check             # what CI runs.
```

Read [docs/local-development.md](docs/local-development.md) first, and
[docs/production-pm2.md](docs/production-pm2.md) when deploying to a host. The
[repository structure](../repository-structure.md) document defines the package
boundaries; `depguard` in `.golangci.yml` enforces them, because documented
conventions decay and enforced ones do not.

## Status

MVP. Deliberately absent: the latency-critical gateway, the Kafka boundary,
the reconciler, replay, the optimisation service and BYOC. Each is real work
with a real reason, and none of them makes the first customer's dashboard
correct.
