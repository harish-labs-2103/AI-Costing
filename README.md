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
open http://localhost:3000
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

## Working here

```bash
make test              # unit tests, race detector on. No Docker needed.
make test-integration  # Testcontainers: real ClickHouse and Postgres.
make sdk-test          # Python SDK, including the wire-format compat suite.
make check             # what CI runs.
```

Read [docs/local-development.md](docs/local-development.md) first. The
[repository structure](../repository-structure.md) document defines the package
boundaries; `depguard` in `.golangci.yml` enforces them, because documented
conventions decay and enforced ones do not.

## Status

MVP. Deliberately absent: the latency-critical gateway, the Kafka boundary,
the reconciler, replay, the optimisation service and BYOC. Each is real work
with a real reason, and none of them makes the first customer's dashboard
correct.
