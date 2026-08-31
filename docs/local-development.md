# Local development

## Requirements

Go 1.25+, Docker, Node 20+, Python 3.9+. Nothing else — every workflow below is
a `make` target.

## The whole stack

```bash
make dev
```

Brings up ClickHouse, Postgres, both services, an OTel Collector and the
dashboard; applies migrations; seeds a development tenant.

| | |
|---|---|
| Dashboard | http://localhost:13000 |
| Query API | http://localhost:18081 |
| OTLP intake (collector) | http://localhost:14318 |
| OTLP intake (direct) | http://localhost:18080 |
| Metrics | http://localhost:19090/metrics |
| Ingest key | `dev-ingest-key` |
| Query key | `dev-query-key` |

**Why the unusual port numbers?** Every host port is the conventional one plus
10000 — Postgres on 15432, the enricher on 18080, the dashboard on 13000. A
machine worth developing this on is already running a Postgres on 5432 and two
or three web servers on 3000-3005, and a stack that refuses to start on a fresh
checkout is a bad first impression. Keeping the last four digits makes the
mapping readable at a glance.

Only the host side moves. Inside the compose network the services still reach
each other on the standard ports.

Any of them can be overridden if the defaults collide too:

```bash
AICOST_POSTGRES_PORT=25432 AICOST_WEB_PORT=3300 make dev
```

The full set is `AICOST_POSTGRES_PORT`, `AICOST_CLICKHOUSE_PORT`,
`AICOST_CLICKHOUSE_HTTP_PORT`, `AICOST_ENRICHER_PORT`,
`AICOST_ENRICHER_METRICS_PORT`, `AICOST_APISERVER_PORT`, `AICOST_WEB_PORT`,
`AICOST_OTLP_HTTP_PORT` and `AICOST_OTLP_GRPC_PORT`. Pass the same values to
`make dev-down`, which reads the same file.

The seeded keys only exist because `AICOST_ENV=development`. `SeedDevTenant`
refuses to run in any other environment — a known credential that reaches a
real deployment is a permanent backdoor, and the only reliable defence is that
the code path is not there.

## Putting data in

```bash
make seed
```

Posts a few dozen spans across three models, two agents and two customers.

Or point a real application at it:

```python
import aicost
from openai import OpenAI

aicost.init(endpoint="http://localhost:18080", api_key="dev-ingest-key")

client = OpenAI()

@aicost.agent("research")
def ask(question: str):
    return client.chat.completions.create(
        model="gpt-4o",
        messages=[{"role": "user", "content": question}],
    )
```

## Reading data out

```bash
curl -s -H "Authorization: Bearer dev-query-key" \
  "http://localhost:18081/v1/costs/summary" | jq

curl -s -H "Authorization: Bearer dev-query-key" \
  "http://localhost:18081/v1/costs/breakdown?group_by=model&group_by=agent" | jq
```

## Custom models and quality

The dev tenant has an admin key only if you create one; the seed makes ingest
and query keys. To try the rate card API:

```bash
HASH=$(printf 'dev-admin-key' | sha256sum | cut -d' ' -f1)
docker exec aicost-postgres-1 psql -U aicost -d aicost -c \
  "INSERT INTO api_keys (id,tenant_id,key_hash,name,scope)
   VALUES ('acme-admin','acme',decode('$HASH','hex'),'dev admin','admin')
   ON CONFLICT (id) DO NOTHING;"

curl -X POST http://localhost:18081/v1/pricing \
  -H "Authorization: Bearer dev-admin-key" -H "Content-Type: application/json" \
  -d '{"provider":"acme-internal","model":"llama-3-70b-finetuned",
       "rates_usd_per_million":{"input":"0.35","output":"0.90"}}'
```

A price published through the API server reaches the enricher on its next rate
card reload. The enricher also reloads on a pricing miss, at most once every
15 seconds, so a newly published rate takes effect while you are still looking
at the terminal rather than at the next five-minute TTL.

Scores go to the ingest service and are read from the query service:

```bash
curl -X POST http://localhost:18080/v1/scores \
  -H "Authorization: Bearer dev-ingest-key" -H "Content-Type: application/json" \
  -d '{"scores":[{"trace_id":"<trace>","span_id":"<span>",
        "name":"helpfulness","kind":"numeric","value":0.82,"source":"model"}]}'

curl -H "Authorization: Bearer dev-query-key" \
  "http://localhost:18081/v1/quality/breakdown?name=helpfulness&group_by=model" | jq
```

## Tests

```bash
make test              # Go unit tests, race detector on. No Docker needed.
make test-integration  # Testcontainers: real ClickHouse and Postgres.
make sdk-test          # Python SDK.
make check             # what CI runs.
```

Unit tests never touch a container. The integration suite starts one pair per
test rather than sharing — a shared database makes tests order-dependent, and
an order-dependent integration suite is one that gets marked flaky and then
ignored.

## Working on the domain

`internal/cost` is the most audited package in the repository and it has no
I/O at all:

```bash
go test ./internal/cost/... -run TestCalculate -v
```

Every fixture in `internal/cost/testdata/` pairs a recorded provider payload
with the rate card in force and the exact expected total. When a provider
changes a response shape, the recording goes in `test/fixtures/providers/`, the
golden case goes in `testdata/`, and neither is ever hand-edited to match the
code.

## Migrations

```bash
make migrate                                    # up, plus the dev tenant
./bin/migrate -direction down -confirm          # one step back
./bin/migrate -target clickhouse                # one store only
```

Migrations are a job, not something a service does at boot: two replicas
booting together would race each other through the same DDL.

ClickHouse has no transactional DDL, so every statement in
`migrations/clickhouse/` is written to be idempotent. Postgres migrations run
inside a transaction together with their bookkeeping row.

## Configuration

Defaults live in `internal/config`. A YAML file layers on top, and
`AICOST_*` environment variables layer on top of that. Everything is validated
at startup and every problem is reported at once — fixing configuration one
restart per mistake is how a deploy window disappears.

Nothing in this repository calls `os.Getenv` at the point of use.

## Deploying

For a single host, see [production-pm2.md](production-pm2.md). For containers,
the Dockerfiles in `deploy/docker/` build the same binaries.

## Common problems

**Dashboard shows nothing.** Check the enricher accepted the spans:
`curl localhost:19090/metrics | grep spans_`. `spans_rejected_total` with
`reason="no_tenant"` means the ingest key was missing.

**Everything is "unpriced".** The model has no rate card entry. Look for
`pricing_lookup_miss_total`, then add the rate to
`migrations/postgres/0003_seed_pricing.up.sql` and re-run `make migrate`.

**Streaming calls cost nothing.** They are recorded as *unknown*, not zero. The
OpenAI client must be called with `stream_options={"include_usage": True}`; the
SDK logs a warning once per process when it is not.
