# Integrating cost, quality and evaluation into an existing product

A plan for a team that already has an AI product in production and wants to
know what it costs, whether it is any good, and whether a cheaper model would
do.

Written against what this platform actually implements. Where something is not
built, it says so rather than describing it as if it were.

---

## The shape of the work

Four phases, each independently useful. Stop after any one of them and you
still have something.

| Phase | You get | Effort | Blocked by |
|---|---|---|---|
| 1. Cost | Total spend, by model | ~1 day | nothing |
| 2. Attribution | Spend by agent, workflow, customer | 2–5 days | a taxonomy decision |
| 3. Quality | A score beside the cost | 3–10 days | deciding what "good" means |
| 4. Evaluation | Cost per quality point; a defensible model switch | ongoing | phases 1–3 |

Phase 2 is the one people underestimate. It is not a code problem — it is
deciding what an "agent" is in your product — and it is the least reversible
thing here, because the answer is baked into every span you have already sent.

---

## Phase 0 — decide before writing code

### 0.1 How spans reach the platform

| Path | Choose when | Cost |
|---|---|---|
| **Python SDK** | Your AI code is Python and you use OpenAI or Anthropic clients | Two lines. Auto-instruments. |
| **Your existing OTel collector** | You already run OpenTelemetry | A pipeline and an exporter. No application change. |
| **Raw OTLP** | Any other language, or a gateway you already own | You emit `gen_ai.*` attributes yourself |

There is no lock-in to the SDK. `POST /v1/traces` takes standard OTLP over
HTTP — protobuf or JSON, gzip optional — and the SDK is a convenience.

If you already run OpenTelemetry, check what your instrumentation emits before
writing anything. These spellings are accepted as-is:

| Meaning | Preferred | Also accepted |
|---|---|---|
| Agent | `aicost.agent_id` | `agent.id`, `gen_ai.agent.id`, `gen_ai.agent.name` |
| Workflow | `aicost.workflow_id` | `workflow.id`, `workflow_id`, `gen_ai.conversation.id` |
| Customer | `aicost.customer_id` | `customer.id`, `customer_id` |
| Environment | `aicost.environment` | `deployment.environment.name`, `deployment.environment`, `env` |
| End user | `aicost.user_id` | `enduser.id`, `user.id` |
| Run | `aicost.run_id` | `run.id`, `trace.run_id` — defaults to the trace id |

LangChain, LlamaIndex and CrewAI already emit several of these. You may need
less instrumentation than you think.

### 0.2 Your attribution taxonomy

**Do this on a whiteboard before you touch code.** Every span you send carries
this shape, and changing your mind later means the old data does not match the
new.

Answer four questions:

- **What is an agent?** A named unit of work that could plausibly be replaced
  by a different model. Not a class, not a service — a job. `contract-reviewer`,
  `support-triage`, `code-explainer`.
- **What is a workflow?** A multi-step run whose total cost is a number
  somebody cares about. If your product does one model call per request, you
  have no workflows, and that is fine — leave it unset rather than inventing
  one.
- **Who is the customer?** *Your customer's* identifier, not yours. This is the
  column that answers "what does serving this account cost us", which is
  usually why finance is in the room.
- **What is an environment?** At minimum `production` and everything else.
  Mixing staging spend into a production total is the fastest way to lose
  trust in the number.

Reserve `aicost.label.*` for anything else. **Hard cap: 16 labels per span**,
keys truncated at 64 bytes, values at 256. Identifiers are capped at 128 bytes.

Never put a unique id in a label. A request id or a UUID as a label value
creates one dictionary entry per request in an analytical store and will
degrade every query you run afterwards.

### 0.3 Redaction

Default is `metadata`: token counts, model, timing and attribution leave your
process; **no prompt or completion content does**. Redaction runs before
export, inside your process, because content scrubbed server-side has already
crossed the network.

| Mode | Behaviour | Choose when |
|---|---|---|
| `metadata` | No content at all | Default. Start here. |
| `hashed` | Salted digest | You need to know whether two calls sent the same prompt |
| `full` | Content with pattern redaction | You have asked your own legal team |

Do not start at `full` intending to tighten later. Spans are retained; content
you exported last month is still exported.

### 0.4 Tenancy and keys

One tenant is one isolation boundary. Everything — costs, scores, prices — is
scoped to the tenant on the API key, never to anything in a request body.

Three scopes, and the distinction matters:

| Scope | Can | Deploy it |
|---|---|---|
| `ingest` | Send spans and scores | In your application. It ends up in config repos and CI logs. |
| `query` | Read cost and quality | In your dashboard's server process only |
| `admin` | Also manage the rate card | Nowhere automated. Use it by hand. |

An ingest key deliberately cannot read your cost data.

---

## Phase 1 — get cost visible

### 1.1 Instrument

```python
import aicost
from openai import OpenAI

aicost.init(
    endpoint="https://aicost.internal",
    api_key=os.environ["AICOST_INGEST_KEY"],
    service_name="support-api",
    environment="production",
)

client = OpenAI()          # instrumented automatically
```

`init()` installs itself as the OpenTelemetry tracer provider when you have
none, and **attaches to yours when you do** — it will not replace a provider
you already configured, so your existing tracing keeps working.

Not Python? Emit these attributes on a span per model call:

```
gen_ai.system              openai | anthropic | aws.bedrock | your-own-name
gen_ai.request.model       what you asked for
gen_ai.response.model      what the provider served   ← priced against this
gen_ai.usage.input_tokens  uncached input only
gen_ai.usage.output_tokens completion, reasoning included
```

### 1.2 Fix streaming before you trust anything

**OpenAI reports no token counts at all for a streaming call** unless you pass
`stream_options={"include_usage": True}`. Streaming is the production default,
so without this most of your spend is recorded as *unknown*.

```python
client.chat.completions.create(
    model="gpt-4o", messages=[...],
    stream=True,
    stream_options={"include_usage": True},   # ← or the call costs "unknown"
)
```

The SDK does not set this for you: it adds a chunk to the stream your own code
iterates, and changing the shape of your response to improve our telemetry is
not a trade we get to make on your behalf. It logs a warning once per process.

### 1.3 Price the models we do not know

Self-hosted models, fine-tunes and internal gateways have no published rate.
Their spans are still stored with full token counts — they show as *unpriced*
in the dashboard — and you publish the rate yourself:

```bash
curl -X POST https://aicost.internal/v1/pricing \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"provider":"acme-internal",
       "model":"llama-3-70b-finetuned",
       "rates_usd_per_million":{"input":"0.35","output":"0.90"},
       "source":"internal GPU cost model v3"}'
```

Four things to know:

- **Rates are decimal strings, not numbers.** `"0.075"` decoded as a float is
  74999999.99999999 nanodollars. More than 9 decimal places is rejected rather
  than silently rounded.
- **A price you publish is yours alone.** It applies to your tenant and shadows
  the published rate card. It is never visible to another tenant.
- **Publishing closes the previous period.** `[Aug 1, Aug 15)` then
  `[Aug 15, ∞)` — they meet without gap or overlap, so a span from August 3rd
  keeps the August 3rd rate forever.
- **Backdating is capped at 365 days**, because beyond that you are silently
  repricing spans that have already been invoiced.

Custom provider names are lowercased and must be `[a-z0-9._-]` starting with a
letter.

### 1.4 Exit criteria

Do not move on until all four hold:

- [ ] `unknown_spans` is zero, or you know exactly which models are unpriced
      and why
- [ ] Your monthly total is within a few percent of your provider invoices
- [ ] `aicost_enricher_spans_dropped_total` is zero
- [ ] Streaming calls report token counts

The variance check is the real one. If it is off by 30%, you are missing
streaming usage, an unpriced model, or a code path that is not instrumented.

---

## Phase 2 — attribution

```python
@aicost.workflow("quarterly-report")     # groups a multi-step run
@aicost.agent("summariser")              # attributes the calls inside
async def summarise(doc): ...

with aicost.scope(customer_id=account.id, labels={"tier": account.tier}):
    await summarise(doc)
```

Attribution lives in `contextvars`, so it follows async tasks and thread pools
and cannot leak between concurrent runs. It is applied to **every** span,
including ones your own code or a third-party library creates — not just calls
the SDK wrapped.

`@workflow` generates a run id when none is in scope, so the calls of one
execution sum back into one number.

**Exit criteria:** every span in production has a tenant, an environment and an
agent. `(no agent attributed)` appearing in the dashboard is a code path
somebody forgot.

---

## Phase 3 — quality

The step that makes the rest worth having. Cost without quality can only ever
tell you to spend less.

### 3.1 Pick one score, not five

Start with a single number that correlates with your users being happy. Adding
scores later is easy; changing what a score means after three months of data is
not.

| Kind | Value | Use for |
|---|---|---|
| `numeric` | any finite number | Judge scores, ratings, similarity |
| `boolean` | 1 or 0 only | Pass/fail checks. The average is your pass rate. |
| `categorical` | a label | Buckets: `helpful`, `refused`, `hallucinated` |

**Categorical scores cannot be averaged** and are not chartable against cost —
the mean of "approved" and "refused" is not a number. Use them for
distribution, not for comparison.

Score names are lowercase `[a-z0-9_.]`, max 64 bytes.

### 3.2 Three ways in, matching how evaluation actually happens

**In-request** — a check that already knows its verdict while the call is open:

```python
answer = client.chat.completions.create(...)
aicost.score("schema_valid", parses_correctly(answer), source=aicost.HEURISTIC)
```

**Asynchronous** — a judge, a nightly suite, anything that runs later:

```python
aicost.record([
    aicost.Score(trace_id=t, span_id=s, name="helpfulness",
                 value=0.82, source=aicost.MODEL, comment="cited the clause"),
])
```

**Human, about a whole run** — omit `span_id`, because no single call is the
thing a person judged:

```python
aicost.record([
    aicost.Score(trace_id=t, name="user_rating", value=5, source=aicost.HUMAN),
])
```

Always set `source`. A human verdict, an LLM judge and a regex are not equally
trustworthy, and a number that mixes them without saying so cannot be defended
in a review.

### 3.3 Two limits that will bite

- **Batch cap: 1000 scores per request.** A backfill needs chunking.
- **Scores must arrive within 7 days of the span.** The read path widens its
  window by that much; a verdict later than that will not join to its call.
  A monthly human review cycle needs rethinking, not retrying.

Re-scoring the same `(trace, span, name)` **replaces** the previous verdict
rather than adding a second one. Correcting a judge is safe.

### 3.4 Wire your existing evaluation in

You probably already have something — a golden set, an LLM judge, a thumbs-up
button. You do not need to move it. Have it emit `aicost.record(...)` with the
trace id alongside whatever it already writes. The platform becomes another
consumer of a signal you already produce.

If you do not have one, start with a heuristic. A schema check or a refusal
detector is worth more on day one than a judge you have not calibrated.

---

## Phase 4 — evaluation and switching models

### 4.1 The number

```
GET /v1/quality/breakdown?name=helpfulness&group_by=model
```

```
model                     scored   mean    cost      $ / quality point   vs best
gpt-4o-mini-2024-07-18        20  68.4%  $0.0071          $0.00052147      best
claude-sonnet-4-20250514      33  87.9%  $0.4729          $0.01630822      31.3×
gpt-4o-2024-08-06             20  85.3%  $0.3649          $0.02137786      41.0×
```

Group by `model`, `provider`, `agent`, `workflow`, `customer` or
`environment`. Grouping by agent is usually where the surprise is: one agent is
almost always paying frontier prices for work a small model does adequately.

### 4.2 A switch you can defend

1. **Baseline.** Two weeks of the current model with the score recorded. One
   week is not enough to see the tail.
2. **Read the spread, not the mean.** A model averaging 0.85 with a floor of
   0.2 fails badly some of the time. That is a different decision from one that
   never drops below 0.8, and the mean hides it.
3. **Shadow the candidate.** Run it on the same inputs without serving its
   output. Score both. This platform does not route traffic — see below — so
   this is your code.
4. **Compare cost per point, per agent.** Not globally. The right model is
   usually different for each agent.
5. **Switch one agent.** Watch the score, not the cost. The cost drop is
   arithmetic; the quality drop is the risk.
6. **Keep scoring.** A model that was fine in March is not guaranteed fine in
   June — providers update snapshots behind aliases.

Price against `gen_ai.response.model`, never the request model. `gpt-4o` is an
alias that moves; the dated snapshot is what you were billed for.

---

## Operating it

### Deployment

| | Use |
|---|---|
| Trying it | `make dev` — full stack, one command |
| One host | `deploy/pm2/` — see [production-pm2.md](production-pm2.md) |
| Kubernetes | `deploy/docker/` — three static images |

You supply ClickHouse and Postgres. Neither is managed by the app.

### Watch these

```bash
curl localhost:9090/metrics | grep -E 'spans_dropped|spans_rejected|lookup_miss'
```

| Metric | Meaning if non-zero |
|---|---|
| `aicost_enricher_spans_dropped_total` | Lost spend data. Should always be zero. |
| `aicost_enricher_spans_rejected_total{reason="no_tenant"}` | Spans arriving without a valid ingest key |
| `aicost_pricing_lookup_miss_total` | A model with no rate card entry |
| `aicost_pricing_rate_card_age_seconds` | Seconds since the rate card last loaded. Climbing without resetting means refreshes are failing. |

**A counter that is absent from the output is the healthy state, not a broken
metric.** These are labelled counters, and Prometheus does not emit a series
until a label combination has been observed once — so a service that has never
dropped a span has no `spans_dropped_total` line at all. Alert on the value
when present; do not alert on absence.

Metrics are on their own port, bound to loopback. The ingest port faces
outward; the metrics port must not. In the local stack the enricher's is
published on `19090`; under PM2 it is `127.0.0.1:9090`.

### Retention and query limits

- Maximum query range: **400 days**
- Maximum groups per breakdown: **1000**
- Cost queries at hourly granularity or coarser are served from a
  pre-aggregated rollup and are fast

---

## What is not built

Be honest with your stakeholders about these.

| Gap | Consequence | Workaround |
|---|---|---|
| **No pricing UI** | Publishing rates is API-only | `curl`, or build a form |
| **No provider bill reconciliation** | Nothing automatically compares your total to the provider's invoice | Do it monthly by hand |
| **Quality breakdown joins the raw span table** | Materially slower than cost queries at scale; there is no rollup, because one would need rewriting every time a score landed | Keep quality ranges short |
| **Python SDK only** | Other languages emit OTLP directly | The OTLP path is fully supported |
| **No gateway or routing** | The platform observes; it does not decide or reroute | Shadow tests are your code |
| **No MCP context propagation** | Spans across an MCP boundary may not join into one trace | Pass `traceparent` yourself |
| **Categorical scores are not chartable against cost** | No mean exists | Use numeric or boolean for comparison |

---

## Traps worth reading twice

These each cost somebody real money before they were handled.

1. **Streaming without `include_usage` reports nothing.** Not zero — nothing.
   Most of a production bill.
2. **Unknown is not zero.** A span with no price or no usage is stored, counted
   in `unknown_spans`, and excluded from the total. A dashboard total that
   silently included them would be the number you cannot reconcile.
3. **OpenAI's `prompt_tokens` includes cached tokens; Anthropic's
   `input_tokens` excludes them.** The SDK normalises both to uncached input.
   If you emit OTLP by hand, you must do this yourself, or every cached call is
   billed twice or half.
4. **Reasoning tokens are inside `output_tokens`.** Adding them again
   double-charges every reasoning-model call.
5. **Money is never a float.** Rates are decimal strings; totals cross the wire
   as integer nanodollars in a JSON *string*, because a JSON number is a double
   in every browser and loses precision past about $9m.
6. **A price you publish is per-tenant.** It will not appear for anyone else,
   including your own other environments if you gave them separate tenants.
7. **Attribution is decided once.** Changing what "agent" means invalidates
   comparisons against your own history.

---

## Week one, concretely

- [ ] Whiteboard the attribution taxonomy (§0.2). Write it down. Circulate it.
- [ ] Stand up the stack: `make dev`
- [ ] Create tenant and keys; put the ingest key in your app's config
- [ ] `aicost.init()` in one service; deploy to staging
- [ ] Confirm spans arrive and are priced
- [ ] Fix streaming (§1.2)
- [ ] Publish rates for self-hosted models (§1.3)
- [ ] Compare a week of staging cost against a provider invoice
- [ ] Only then: production, and phase 2
