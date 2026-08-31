// PM2 process definitions for a single-host production deployment.
//
// Run from anywhere:
//
//   pm2 start deploy/pm2/ecosystem.config.js --env production
//
// Two things about this stack shape the configuration, and both are the kind
// of default that fails silently rather than loudly:
//
// 1. kill_timeout. PM2 defaults to 1600ms between the stop signal and SIGKILL.
//    The enricher drains its HTTP server for up to 20s and then flushes its
//    final batch to ClickHouse for up to 30s. At the default, every restart
//    would SIGKILL it mid-drain and silently lose the buffered spans — which
//    is indistinguishable from customers spending less money.
//
// 2. exec_mode. Cluster mode is a Node.js feature; it cannot fork a Go binary.
//    The Go services run one instance per host in fork mode, and horizontal
//    scale means more hosts behind a load balancer, not a larger `instances`.
//    Only the dashboard gets cluster mode, and only it gets a genuinely
//    zero-downtime `pm2 reload`.

const fs = require("fs");
const path = require("path");

const root = path.resolve(__dirname, "..", "..");
const envFile = process.env.AICOST_ENV_FILE || path.join(__dirname, ".env.production");

/**
 * Reads a KEY=value file.
 *
 * Deliberately not dotenv: the repository root has no package.json and no
 * node_modules, and adding one so that a process manager can read twelve lines
 * of configuration is a poor trade.
 */
function loadEnvFile(file) {
  if (!fs.existsSync(file)) return {};

  const out = {};
  for (const raw of fs.readFileSync(file, "utf8").split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;

    const eq = line.indexOf("=");
    if (eq === -1) continue;

    const key = line.slice(0, eq).trim();
    let value = line.slice(eq + 1).trim();
    if (
      (value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'"))
    ) {
      value = value.slice(1, -1);
    }
    out[key] = value;
  }
  return out;
}

// The real environment wins over the file, so an operator can override one
// value on the command line without editing anything.
const env = { ...loadEnvFile(envFile), ...process.env };

/**
 * Fails before PM2 starts anything.
 *
 * The services already validate their own configuration and refuse to boot
 * without it — but a process that exits immediately under `autorestart` is a
 * crash loop, and the real error scrolls past in a log nobody is tailing yet.
 * Failing here puts the reason on the operator's terminal instead.
 */
function require_(...keys) {
  const missing = keys.filter((k) => !env[k]);
  if (missing.length > 0) {
    throw new Error(
      `aicost/pm2: missing required configuration: ${missing.join(", ")}\n` +
        `Set them in ${envFile} (see .env.production.example) or in the environment.`,
    );
  }
}

require_("AICOST_POSTGRES_DSN", "AICOST_CLICKHOUSE_ADDRS", "AICOST_WEB_API_KEY");

// The repository ships development keys so that `make dev` works in one
// command. Reaching production with one is a permanent backdoor, so the same
// refusal that guards SeedDevTenant guards this.
for (const [key, value] of Object.entries(env)) {
  if (/^AICOST_/.test(key) && /^dev-(ingest|query)-key$/.test(String(value))) {
    throw new Error(
      `aicost/pm2: ${key} is set to the development key ${value}. ` +
        `Development credentials must never run in production.`,
    );
  }
}

const logDir = env.AICOST_LOG_DIR || path.join(root, "logs");
fs.mkdirSync(logDir, { recursive: true });

const shared = {
  // Go binaries are executed directly. Without this PM2 would try to run them
  // through node.
  //
  // PM2 launches a non-Node script through a shell, and it does not quote the
  // command. Every app below therefore sets `cwd` and gives `script` as a path
  // relative to it: an absolute path is interpolated into that shell verbatim,
  // so a checkout under a directory containing a space — "/srv/AI cost", a
  // macOS "Application Support", any home directory with a space in the user's
  // name — is split into two words and fails with a confusing "No such file or
  // directory" naming only the first half. `cwd` is passed to spawn as an
  // argument rather than through the shell, so it can contain anything.
  interpreter: "none",
  exec_mode: "fork",
  instances: 1,

  autorestart: true,

  // A process that dies inside min_uptime counts as a failed start. Together
  // with max_restarts this turns a bad DSN into five attempts and a stopped
  // process, rather than a crash loop that fills a disk with logs overnight.
  min_uptime: "30s",
  max_restarts: 5,

  // A database that is down comes back in minutes, not milliseconds. Backing
  // off keeps a dependency outage from becoming a second incident on this host.
  exp_backoff_restart_delay: 2000,

  // SIGTERM rather than PM2's default SIGINT. Both are handled identically by
  // these binaries, and using the same signal PM2, Docker and Kubernetes all
  // send means shutdown behaviour is not a function of how the service happens
  // to be deployed today.
  kill_signal: "SIGTERM",

  // These services log structured JSON to stdout. PM2's own timestamp prefix
  // would put text in front of every line and break every JSON log parser
  // downstream; the log lines already carry their own timestamp.
  time: false,
  merge_logs: true,

  // No max_memory_restart on the Go services. Their queues are bounded, so
  // growing memory is a symptom to investigate rather than something to paper
  // over by killing a process that is holding unwritten cost data.
};

const goEnv = {
  AICOST_ENV: env.AICOST_ENV || "production",
  AICOST_LOG_LEVEL: env.AICOST_LOG_LEVEL || "info",
  AICOST_LOG_FORMAT: "json",
  AICOST_POSTGRES_DSN: env.AICOST_POSTGRES_DSN,
  AICOST_CLICKHOUSE_ADDRS: env.AICOST_CLICKHOUSE_ADDRS,
  AICOST_CLICKHOUSE_DATABASE: env.AICOST_CLICKHOUSE_DATABASE || "aicost",
  AICOST_CLICKHOUSE_USERNAME: env.AICOST_CLICKHOUSE_USERNAME || "default",
  AICOST_CLICKHOUSE_PASSWORD: env.AICOST_CLICKHOUSE_PASSWORD || "",
  AICOST_TELEMETRY_OTLP_ENDPOINT: env.AICOST_TELEMETRY_OTLP_ENDPOINT || "",
};

module.exports = {
  apps: [
    {
      ...shared,
      name: "aicost-enricher",
      script: "./bin/enricher",
      cwd: root,

      // 20s HTTP drain + up to 30s for the final ClickHouse batch, plus room
      // to spare. Lowering this trades customer cost data for a faster deploy.
      kill_timeout: 65000,

      env: {
        ...goEnv,
        AICOST_HTTP_ADDR: env.AICOST_ENRICHER_ADDR || "0.0.0.0:8080",
        AICOST_TELEMETRY_METRICS_ADDR: env.AICOST_ENRICHER_METRICS_ADDR || "127.0.0.1:9090",
        AICOST_ENRICHER_BATCH_SIZE: env.AICOST_ENRICHER_BATCH_SIZE || "5000",
        AICOST_ENRICHER_FLUSH_INTERVAL: env.AICOST_ENRICHER_FLUSH_INTERVAL || "2s",
        AICOST_ENRICHER_QUEUE_SIZE: env.AICOST_ENRICHER_QUEUE_SIZE || "50000",
      },

      out_file: path.join(logDir, "enricher.log"),
      error_file: path.join(logDir, "enricher.error.log"),
    },

    {
      ...shared,
      name: "aicost-apiserver",
      script: "./bin/apiserver",
      cwd: root,

      // Read-only and stateless: nothing to flush, so this is the HTTP drain
      // window plus a margin.
      kill_timeout: 30000,

      env: {
        ...goEnv,
        // Bound to loopback by default. The query API is meant to sit behind a
        // TLS-terminating reverse proxy; binding it to 0.0.0.0 by default would
        // publish an authenticated cost API straight onto the public interface
        // of any host that used this file unchanged.
        AICOST_HTTP_ADDR: env.AICOST_APISERVER_ADDR || "127.0.0.1:8081",
        AICOST_TELEMETRY_METRICS_ADDR: env.AICOST_APISERVER_METRICS_ADDR || "127.0.0.1:9091",
      },

      out_file: path.join(logDir, "apiserver.log"),
      error_file: path.join(logDir, "apiserver.error.log"),
    },

    {
      name: "aicost-web",

      // The standalone build. PM2 runs the Node server directly rather than
      // `npm run start`, so signals reach the server instead of stopping at an
      // npm wrapper that never forwards them.
      script: "./server.js",
      cwd: path.join(root, "web", ".next", "standalone"),

      // Node, so cluster mode works — and only here does `pm2 reload` mean
      // genuinely zero downtime.
      exec_mode: "cluster",
      instances: Number(env.AICOST_WEB_INSTANCES || 2),

      autorestart: true,
      min_uptime: "30s",
      max_restarts: 5,
      exp_backoff_restart_delay: 2000,
      kill_signal: "SIGTERM",
      kill_timeout: 10000,
      merge_logs: true,
      time: false,

      // Node, unlike the Go services, does leak, and a dashboard worker is
      // cheap to replace: cluster mode restarts one instance at a time.
      max_memory_restart: env.AICOST_WEB_MAX_MEMORY || "512M",

      env: {
        NODE_ENV: "production",
        PORT: env.AICOST_WEB_PORT || "3000",
        // Loopback by default, for the same reason as the API server.
        HOSTNAME: env.AICOST_WEB_HOSTNAME || "127.0.0.1",

        // Server-side only. Never prefixed with NEXT_PUBLIC_, which would
        // compile the key into the browser bundle and hand every visitor a
        // credential that reads the whole tenant's cost data.
        AICOST_API_URL: env.AICOST_API_URL || "http://127.0.0.1:8081",
        AICOST_API_KEY: env.AICOST_WEB_API_KEY,
      },

      out_file: path.join(logDir, "web.log"),
      error_file: path.join(logDir, "web.error.log"),
    },
  ],
};
