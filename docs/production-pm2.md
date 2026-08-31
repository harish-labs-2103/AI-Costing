# Production deployment with PM2

For running the platform on a single host. If you are deploying to Kubernetes,
use the Dockerfiles in `deploy/docker/` instead — this document is for the case
where a VM and a process manager are the right amount of infrastructure.

PM2 supervises three things here: two static Go binaries and the Next.js
standalone server. ClickHouse and Postgres are assumed to be running already,
managed separately.

---

## First deploy

```bash
# 1. Configuration. The file is gitignored; it holds a password and a key.
cp deploy/pm2/.env.production.example deploy/pm2/.env.production
$EDITOR deploy/pm2/.env.production

# 2. Build. Static binaries plus the standalone dashboard bundle.
make build-production

# 3. Schema. A job that runs to completion, never a supervised service.
make prod-migrate

# 4. Start.
make pm2-start

# 5. Survive a reboot.
make pm2-persist        # then run the printed `pm2 startup` command as root
make pm2-logrotate      # 100MB, 14 files, compressed
```

## Subsequent deploys

```bash
git pull
make build-production
make prod-migrate       # no-op when there is nothing new
make pm2-reload
```

---

## The two settings that matter

Everything else in `deploy/pm2/ecosystem.config.js` is ordinary. These two are
the ones whose defaults quietly lose data.

### `kill_timeout`

PM2 waits **1600ms** by default between the stop signal and `SIGKILL`.

The enricher needs far longer. On `SIGTERM` it stops accepting requests, drains
its HTTP server for up to 20s, and then flushes its final batch to ClickHouse
for up to 30s. At the default it would be killed mid-drain on **every restart**,
losing whatever was buffered — and lost spans are indistinguishable from
customers spending less money, so nothing downstream would report it.

It is set to `65000`. Lowering it trades customer cost data for a faster deploy.

Verified: with the flush interval raised so nothing could flush on its own, 36
ingested spans sat in the queue with ClickHouse still reporting the previous
count. After `pm2 stop`, all 36 had landed.

### `exec_mode`

Cluster mode is a Node.js feature — it cannot fork a Go binary. So:

| | mode | instances | `pm2 reload` |
|---|---|---|---|
| `aicost-enricher` | fork | 1 | restart, with a gap |
| `aicost-apiserver` | fork | 1 | restart, with a gap |
| `aicost-web` | cluster | 2 | genuinely zero-downtime |

Measured on one host: 400 dashboard requests spanning a reload returned 400
× 200. The same test against the API server returned 576 × 200 and **24
connection refusals** — a sub-second gap, but a real one.

**So `pm2 reload` is not zero-downtime for the Go services.** That is usually
fine — OTel collectors retry ingest, and the dashboard is a human refreshing a
page — but if it is not fine for you, the answer is a second host behind a load
balancer, not a larger `instances` count. Two PM2 instances of the same Go
binary on one host would simply fight over the port.

---

## What the config guards against

`ecosystem.config.js` refuses to load, before PM2 starts anything, when:

- `AICOST_POSTGRES_DSN`, `AICOST_CLICKHOUSE_ADDRS` or `AICOST_WEB_API_KEY` is
  missing. The services validate their own configuration and exit, but a
  process that exits immediately under `autorestart` is a crash loop, and the
  real error scrolls past in a log nobody is tailing yet.
- Any `AICOST_*` variable is set to `dev-ingest-key` or `dev-query-key`. The
  repository ships those so `make dev` works in one command; one reaching
  production is a permanent backdoor.

Related, and enforced in the binary rather than here: `migrate -seed-dev-tenant`
requires `AICOST_ENV` to be **explicitly** `development` or `test`. It is not
enough for it to be unset — config defaulting would resolve that to
`development` and turn the guard into permission granted by omission.

## Listeners

Only the enricher faces outward, because customer collectors post OTLP to it.
The query API, the dashboard and both metrics endpoints bind to loopback and
expect a TLS-terminating reverse proxy in front. Changing them to `0.0.0.0`
publishes them on every interface of the host.

None of these binaries speak TLS.

## Logs

Structured JSON on stdout, captured by PM2 to `logs/` (override with
`AICOST_LOG_DIR`).

`time: false` is set deliberately: PM2's own timestamp prefix would put text in
front of every line and break every JSON log parser downstream. The lines
already carry their own timestamp.

```bash
make pm2-logs
pm2 logs aicost-enricher --err --lines 200
```

## Restart policy

`min_uptime: 30s`, `max_restarts: 5`, exponential backoff from 2s.

A process that dies inside 30s counts as a failed start, so a bad DSN produces
five attempts and then a stopped process — not a crash loop that fills the disk
overnight. A database outage backs off instead of hammering.

There is no `max_memory_restart` on the Go services. Their queues are bounded,
so growing memory is a symptom worth investigating rather than something to
paper over by killing a process holding unwritten cost data. The dashboard does
have one: Node leaks, and cluster mode replaces a worker without downtime.

## Health

```bash
curl localhost:8080/readyz     # enricher  → checks ClickHouse and Postgres
curl localhost:8081/readyz     # apiserver
curl localhost:9090/metrics    # enricher metrics
```

Point the load balancer at `/readyz`, not `/healthz`. `/healthz` deliberately
touches no dependency: a liveness probe that fails when the database is down
gets the process killed and restarted into the same outage, turning a degraded
service into no service at all.

## Troubleshooting

**A service crash-loops on start.** `tail logs/<name>.error.log`. Configuration
is validated at startup and every problem is reported at once, so the first
error message is the complete list.

**Spend looks lower than expected.** `curl localhost:9090/metrics | grep spans_`.
`spans_dropped_total` should be zero — anything else is lost cost data.
`spans_rejected_total{reason="no_tenant"}` means spans are arriving without a
valid ingest key.

**Everything reads as unpriced.** `pricing_lookup_miss_total` names the
provider. The model has no rate card row; add it to the `prices` table.

**The dashboard renders unstyled.** The standalone build needs `.next/static`
and `public/` copied into it. `make build-production` does this; running
`npm run build` alone does not.
