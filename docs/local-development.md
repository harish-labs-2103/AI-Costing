# Local development

## Requirements

Go 1.24+, Docker, Node 20+, Python 3.9+. Nothing else — every workflow below is
a `make` target.

## The whole stack

```bash
make dev
```

Brings up ClickHouse, Postgres, both services, an OTel Collector and the
dashboard; applies migrations; seeds a development tenant.

| | |
|---|---|
| Dashboard | http://localhost:3000 |
| Query API | http://localhost:8081 |
| OTLP intake (collector) | http://localhost:4318 |
| OTLP intake (direct) | http://localhost:8080 |
| Metrics | http://localhost:9090/metrics |
| Ingest key | `dev-ingest-key` |
| Query key | `dev-query-key` |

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

aicost.init(endpoint="http://localhost:8080", api_key="dev-ingest-key")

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
  "http://localhost:8081/v1/costs/summary" | jq

curl -s -H "Authorization: Bearer dev-query-key" \
  "http://localhost:8081/v1/costs/breakdown?group_by=model&group_by=agent" | jq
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

## Common problems

**Dashboard shows nothing.** Check the enricher accepted the spans:
`curl localhost:9090/metrics | grep spans_`. `spans_rejected_total` with
`reason="no_tenant"` means the ingest key was missing.

**Everything is "unpriced".** The model has no rate card entry. Look for
`pricing_lookup_miss_total`, then add the rate to
`migrations/postgres/0003_seed_pricing.up.sql` and re-run `make migrate`.

**Streaming calls cost nothing.** They are recorded as *unknown*, not zero. The
OpenAI client must be called with `stream_options={"include_usage": True}`; the
SDK logs a warning once per process when it is not.
