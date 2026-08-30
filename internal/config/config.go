// Package config loads and validates process configuration once, at startup.
//
// Nothing in this repository calls os.Getenv at the point of use. A missing
// variable read lazily inside a request handler turns a configuration mistake
// into a production incident an hour after a clean-looking deploy; read here,
// it is a process that refuses to start.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EnvPrefix namespaces every environment override.
const EnvPrefix = "AICOST_"

// Duration is a time.Duration that reads as "30s" in YAML and in the
// environment, rather than as a nanosecond integer nobody can review.
type Duration time.Duration

// D returns the underlying time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML reads a duration written as "30s".
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	return d.Parse(s)
}

// Parse reads a Go duration string, used for both YAML and environment values.
func (d *Duration) Parse(s string) error {
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("config: %q is not a duration: %w", s, err)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) String() string { return time.Duration(d).String() }

// Config is the whole of a process's configuration. One struct, so that
// "what does this service need to run" is answerable by reading one type.
type Config struct {
	Service string `yaml:"service"`
	Env     string `yaml:"env"`

	Log        Log        `yaml:"log"`
	HTTP       HTTP       `yaml:"http"`
	ClickHouse ClickHouse `yaml:"clickhouse"`
	Postgres   Postgres   `yaml:"postgres"`
	Pricing    Pricing    `yaml:"pricing"`
	Enricher   Enricher   `yaml:"enricher"`
	Telemetry  Telemetry  `yaml:"telemetry"`
}

// Log controls how this process writes its own logs.
type Log struct {
	Level  string `yaml:"level"`  // debug | info | warn | error
	Format string `yaml:"format"` // json | text
}

// HTTP is the server surface of a binary.
type HTTP struct {
	Addr            string   `yaml:"addr"`
	ReadTimeout     Duration `yaml:"read_timeout"`
	WriteTimeout    Duration `yaml:"write_timeout"`
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	MaxBodyBytes    int64    `yaml:"max_body_bytes"`
}

// ClickHouse is the analytical store connection.
type ClickHouse struct {
	Addrs        []string `yaml:"addrs"`
	Database     string   `yaml:"database"`
	Username     string   `yaml:"username"`
	Password     string   `yaml:"password"`
	DialTimeout  Duration `yaml:"dial_timeout"`
	MaxOpenConns int      `yaml:"max_open_conns"`
}

// Postgres is the control-plane store connection.
type Postgres struct {
	DSN         string   `yaml:"dsn"`
	MaxConns    int32    `yaml:"max_conns"`
	DialTimeout Duration `yaml:"dial_timeout"`
}

// Pricing controls rate card freshness.
type Pricing struct {
	// RefreshInterval bounds how stale a rate card can be. Prices change
	// monthly, so minutes is generous; the value exists so that staleness is
	// a number someone chose rather than an accident.
	RefreshInterval Duration `yaml:"refresh_interval"`
}

// Enricher controls the write path: batching, buffering and back pressure.
type Enricher struct {
	// BatchSize and FlushInterval trade write amplification against pipeline
	// lag. ClickHouse punishes small frequent inserts with too many parts, so
	// the batch is deliberately large and the interval bounds the latency.
	BatchSize     int      `yaml:"batch_size"`
	FlushInterval Duration `yaml:"flush_interval"`
	Workers       int      `yaml:"workers"`

	// QueueSize is the bounded buffer between intake and the writer. Bounded,
	// because an unbounded queue does not prevent data loss under overload —
	// it converts it into an OOM that loses everything already buffered.
	QueueSize int `yaml:"queue_size"`
}

// Telemetry is how this process reports on itself.
type Telemetry struct {
	OTLPEndpoint string  `yaml:"otlp_endpoint"`
	MetricsAddr  string  `yaml:"metrics_addr"`
	SampleRatio  float64 `yaml:"sample_ratio"`
}

// Default is the baseline every process starts from. A config file and the
// environment layer on top; anything not mentioned keeps these values.
func Default() Config {
	return Config{
		Service: "aicost",
		Env:     "development",
		Log:     Log{Level: "info", Format: "json"},
		HTTP: HTTP{
			Addr:            ":8080",
			ReadTimeout:     Duration(15 * time.Second),
			WriteTimeout:    Duration(30 * time.Second),
			ShutdownTimeout: Duration(20 * time.Second),
			MaxBodyBytes:    8 << 20,
		},
		ClickHouse: ClickHouse{
			Addrs:        []string{"localhost:9000"},
			Database:     "aicost",
			Username:     "default",
			DialTimeout:  Duration(5 * time.Second),
			MaxOpenConns: 10,
		},
		Postgres: Postgres{
			DSN:         "postgres://aicost:aicost@localhost:5432/aicost?sslmode=disable",
			MaxConns:    10,
			DialTimeout: Duration(5 * time.Second),
		},
		Pricing:  Pricing{RefreshInterval: Duration(5 * time.Minute)},
		Enricher: Enricher{BatchSize: 5000, FlushInterval: Duration(2 * time.Second), Workers: 4, QueueSize: 50_000},
		Telemetry: Telemetry{
			MetricsAddr: ":9090",
			SampleRatio: 0.05,
		},
	}
}

// Load reads defaults, then the file at path if it is non-empty, then
// environment overrides, then validates. The last step is the point of the
// whole package.
func Load(path string) (Config, error) {
	cfg := Default()

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return Config{}, fmt.Errorf("config: parse %s: %w", path, err)
		}
	}

	if err := cfg.applyEnv(); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// applyEnv binds environment variables explicitly.
//
// Explicit and boring on purpose: a reflection-driven binder makes the set of
// supported variables un-greppable, and the first question in an incident is
// always "what is this process actually configured with".
func (c *Config) applyEnv() error {
	var errs []error

	str := func(key string, dst *string) {
		if v, ok := os.LookupEnv(EnvPrefix + key); ok {
			*dst = v
		}
	}
	dur := func(key string, dst *Duration) {
		if v, ok := os.LookupEnv(EnvPrefix + key); ok {
			if err := dst.Parse(v); err != nil {
				errs = append(errs, fmt.Errorf("%s%s: %w", EnvPrefix, key, err))
			}
		}
	}
	num := func(key string, set func(int64)) {
		if v, ok := os.LookupEnv(EnvPrefix + key); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s%s: %q is not a number", EnvPrefix, key, v))
				return
			}
			set(n)
		}
	}

	str("SERVICE", &c.Service)
	str("ENV", &c.Env)
	str("LOG_LEVEL", &c.Log.Level)
	str("LOG_FORMAT", &c.Log.Format)

	str("HTTP_ADDR", &c.HTTP.Addr)
	dur("HTTP_READ_TIMEOUT", &c.HTTP.ReadTimeout)
	dur("HTTP_WRITE_TIMEOUT", &c.HTTP.WriteTimeout)
	dur("HTTP_SHUTDOWN_TIMEOUT", &c.HTTP.ShutdownTimeout)
	num("HTTP_MAX_BODY_BYTES", func(n int64) { c.HTTP.MaxBodyBytes = n })

	if v, ok := os.LookupEnv(EnvPrefix + "CLICKHOUSE_ADDRS"); ok {
		c.ClickHouse.Addrs = splitList(v)
	}
	str("CLICKHOUSE_DATABASE", &c.ClickHouse.Database)
	str("CLICKHOUSE_USERNAME", &c.ClickHouse.Username)
	str("CLICKHOUSE_PASSWORD", &c.ClickHouse.Password)
	num("CLICKHOUSE_MAX_OPEN_CONNS", func(n int64) { c.ClickHouse.MaxOpenConns = int(n) })

	str("POSTGRES_DSN", &c.Postgres.DSN)
	num("POSTGRES_MAX_CONNS", func(n int64) { c.Postgres.MaxConns = int32(n) })

	dur("PRICING_REFRESH_INTERVAL", &c.Pricing.RefreshInterval)

	num("ENRICHER_BATCH_SIZE", func(n int64) { c.Enricher.BatchSize = int(n) })
	dur("ENRICHER_FLUSH_INTERVAL", &c.Enricher.FlushInterval)
	num("ENRICHER_WORKERS", func(n int64) { c.Enricher.Workers = int(n) })
	num("ENRICHER_QUEUE_SIZE", func(n int64) { c.Enricher.QueueSize = int(n) })

	str("TELEMETRY_OTLP_ENDPOINT", &c.Telemetry.OTLPEndpoint)
	str("TELEMETRY_METRICS_ADDR", &c.Telemetry.MetricsAddr)
	if v, ok := os.LookupEnv(EnvPrefix + "TELEMETRY_SAMPLE_RATIO"); ok {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			errs = append(errs, fmt.Errorf("%sTELEMETRY_SAMPLE_RATIO: %q is not a number", EnvPrefix, v))
		} else {
			c.Telemetry.SampleRatio = f
		}
	}

	return errors.Join(errs...)
}

// Validate reports every problem at once. Fixing configuration one restart per
// mistake is how a deploy window disappears.
func (c Config) Validate() error {
	var errs []error
	require := func(cond bool, format string, args ...any) {
		if !cond {
			errs = append(errs, fmt.Errorf(format, args...))
		}
	}

	require(c.Service != "", "config: service must be set")
	require(c.Env != "", "config: env must be set")

	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("config: log.level %q must be debug, info, warn or error", c.Log.Level))
	}
	switch strings.ToLower(c.Log.Format) {
	case "json", "text":
	default:
		errs = append(errs, fmt.Errorf("config: log.format %q must be json or text", c.Log.Format))
	}

	require(c.HTTP.Addr != "", "config: http.addr must be set")
	require(c.HTTP.MaxBodyBytes > 0, "config: http.max_body_bytes must be positive")
	require(c.HTTP.ShutdownTimeout > 0, "config: http.shutdown_timeout must be positive")

	require(len(c.ClickHouse.Addrs) > 0, "config: clickhouse.addrs must not be empty")
	require(c.ClickHouse.Database != "", "config: clickhouse.database must be set")
	require(c.ClickHouse.MaxOpenConns > 0, "config: clickhouse.max_open_conns must be positive")

	require(c.Postgres.DSN != "", "config: postgres.dsn must be set")
	require(c.Postgres.MaxConns > 0, "config: postgres.max_conns must be positive")

	require(c.Pricing.RefreshInterval > 0, "config: pricing.refresh_interval must be positive")

	require(c.Enricher.BatchSize > 0, "config: enricher.batch_size must be positive")
	require(c.Enricher.FlushInterval > 0, "config: enricher.flush_interval must be positive")
	require(c.Enricher.Workers > 0, "config: enricher.workers must be positive")
	require(c.Enricher.QueueSize >= c.Enricher.BatchSize,
		"config: enricher.queue_size (%d) must be at least batch_size (%d), or a full batch can never be assembled",
		c.Enricher.QueueSize, c.Enricher.BatchSize)

	require(c.Telemetry.SampleRatio >= 0 && c.Telemetry.SampleRatio <= 1,
		"config: telemetry.sample_ratio must be between 0 and 1, got %v", c.Telemetry.SampleRatio)

	return errors.Join(errs...)
}

// Redacted returns a copy safe to log. Credentials are the one thing that must
// never reach a log line, and the safest way to guarantee that is to make the
// loggable form a different value.
func (c Config) Redacted() Config {
	out := c
	if out.ClickHouse.Password != "" {
		out.ClickHouse.Password = "[redacted]"
	}
	out.Postgres.DSN = redactDSN(out.Postgres.DSN)
	return out
}

func redactDSN(dsn string) string {
	// Replaces the password between the first colon and the last "at" sign,
	// leaving the scheme, user, host and database readable in a log line.
	at := strings.LastIndex(dsn, "@")
	if at < 0 {
		return dsn
	}
	scheme := strings.Index(dsn, "://")
	if scheme < 0 {
		return dsn
	}
	creds := dsn[scheme+3 : at]
	colon := strings.Index(creds, ":")
	if colon < 0 {
		return dsn
	}
	return dsn[:scheme+3] + creds[:colon] + ":[redacted]" + dsn[at:]
}

func splitList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
