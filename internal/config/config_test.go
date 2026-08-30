package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoad_FileThenEnv(t *testing.T) {
	path := writeConfig(t, `
service: enricher
env: staging
http:
  addr: ":9000"
  read_timeout: 45s
clickhouse:
  addrs: ["ch-1:9000", "ch-2:9000"]
  database: aicost_staging
`)
	t.Setenv(EnvPrefix+"HTTP_ADDR", ":7777")
	t.Setenv(EnvPrefix+"CLICKHOUSE_ADDRS", "ch-3:9000, ch-4:9000")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Service != "enricher" || cfg.Env != "staging" {
		t.Errorf("service/env = %q/%q", cfg.Service, cfg.Env)
	}
	if cfg.HTTP.Addr != ":7777" {
		t.Errorf("http.addr = %q, want the environment to win over the file", cfg.HTTP.Addr)
	}
	if cfg.HTTP.ReadTimeout.D() != 45*time.Second {
		t.Errorf("read_timeout = %v, want 45s", cfg.HTTP.ReadTimeout)
	}
	if len(cfg.ClickHouse.Addrs) != 2 || cfg.ClickHouse.Addrs[0] != "ch-3:9000" {
		t.Errorf("clickhouse.addrs = %v", cfg.ClickHouse.Addrs)
	}
	// Untouched keys keep their defaults rather than becoming zero values.
	if cfg.Enricher.BatchSize != Default().Enricher.BatchSize {
		t.Errorf("batch_size = %d, want the default to survive a partial file", cfg.Enricher.BatchSize)
	}
}

func TestLoad_ReportsEveryProblemAtOnce(t *testing.T) {
	path := writeConfig(t, `
log:
  level: verbose
http:
  addr: ""
  max_body_bytes: 0
telemetry:
  sample_ratio: 4
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("want validation errors, got nil")
	}
	msg := err.Error()
	for _, want := range []string{"log.level", "http.addr", "http.max_body_bytes", "telemetry.sample_ratio"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error does not mention %s; one restart per mistake is the failure mode this avoids:\n%s", want, msg)
		}
	}
}

func TestValidate_QueueMustHoldAtLeastOneBatch(t *testing.T) {
	cfg := Default()
	cfg.Enricher.QueueSize = 10
	cfg.Enricher.BatchSize = 5000
	if err := cfg.Validate(); err == nil {
		t.Fatal("want an error when the queue cannot hold a batch")
	}
}

func TestLoad_BadDurationIsRejectedAtStartup(t *testing.T) {
	t.Setenv(EnvPrefix+"PRICING_REFRESH_INTERVAL", "5 minutes")
	if _, err := Load(""); err == nil {
		t.Fatal("want an error for an unparseable duration")
	}
}

func TestRedacted_HidesCredentials(t *testing.T) {
	cfg := Default()
	cfg.Postgres.DSN = "postgres://aicost:s3cret@db:5432/aicost?sslmode=disable"
	cfg.ClickHouse.Password = "hunter2"

	got := cfg.Redacted()
	if strings.Contains(got.Postgres.DSN, "s3cret") {
		t.Errorf("password leaked into loggable config: %s", got.Postgres.DSN)
	}
	if !strings.Contains(got.Postgres.DSN, "aicost:[redacted]@db:5432") {
		t.Errorf("redacted DSN lost its shape: %s", got.Postgres.DSN)
	}
	if got.ClickHouse.Password != "[redacted]" {
		t.Errorf("clickhouse password = %q", got.ClickHouse.Password)
	}
	if cfg.ClickHouse.Password != "hunter2" {
		t.Error("Redacted must not mutate the original config")
	}
}
