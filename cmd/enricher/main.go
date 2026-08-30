// Command enricher receives OTLP spans, prices them, and writes them to
// ClickHouse.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/enricher"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/clickhouse"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
)

// version is stamped by the build. See the Makefile.
var version = "dev"

func main() {
	configPath := flag.String("config", os.Getenv("AICOST_CONFIG"), "path to a config file")
	flag.Parse()

	if err := run(*configPath); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "enricher: %v\n", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	cfg.Service = "enricher"

	log := observability.NewLogger(cfg.Log, cfg.Service, cfg.Env)
	metrics := observability.NewMetrics()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := observability.InitTracing(ctx, cfg.Telemetry, cfg.Service, cfg.Env, version)
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(context.WithoutCancel(ctx)) }()

	pg, err := postgres.New(ctx, cfg.Postgres, log)
	if err != nil {
		return err
	}
	defer pg.Close()

	ch, err := clickhouse.New(ctx, cfg.ClickHouse, log, metrics)
	if err != nil {
		return err
	}
	defer func() { _ = ch.Close() }()

	// The rate card is loaded before the listener opens. Serving intake with
	// an empty rate card would price a burst of spans as unknown and require a
	// replay to repair.
	cache := pricing.NewCache(postgres.NewPriceRepository(pg), cfg.Pricing.RefreshInterval.D(), log)
	if err := cache.Refresh(ctx); err != nil {
		return fmt.Errorf("initial rate card load: %w", err)
	}
	go cache.Run(ctx)

	svc := enricher.New(pricing.NewResolver(cache), ch, cfg.Enricher, log, metrics)

	// The writer outlives the signal context on purpose. On SIGTERM the HTTP
	// server drains for up to ShutdownTimeout, and every request it is still
	// serving enqueues spans. A writer cancelled by the same signal would stop
	// before those arrive, and they would be lost with nothing to report it.
	// Order is: stop accepting, then stop writing.
	writerCtx, stopWriter := context.WithCancel(context.WithoutCancel(ctx))
	writerDone := make(chan struct{})
	go func() { defer close(writerDone); _ = svc.Run(writerCtx) }()

	auth := postgres.NewTenantStore(pg)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/traces", httpx.Chain(
		enricher.NewReceiver(svc, log, metrics).Handler(),
		httpx.MaxBytes(cfg.HTTP.MaxBodyBytes),
		httpx.Authenticate(auth, httpx.ScopeIngest, log),
	).ServeHTTP)
	mux.HandleFunc("GET /healthz", httpx.Live())
	mux.HandleFunc("GET /readyz", httpx.Ready(
		httpx.Check{Name: "clickhouse", Probe: ch.Ping},
		httpx.Check{Name: "postgres", Probe: pg.Ping},
	))
	mux.Handle("GET /metrics", metrics.Handler())

	handler := httpx.Chain(mux, httpx.RequestID(), httpx.Recover(log), httpx.AccessLog(log))

	log.Info("starting", "version", version, "addr", cfg.HTTP.Addr, "config", cfg.Redacted())

	// Returns only once the server has finished draining in-flight requests.
	err = httpx.Serve(ctx, cfg.HTTP, handler, log)

	// No new spans can arrive now. The writer drains what is buffered and
	// flushes it, which is what turns a rolling deploy into zero lost spans
	// rather than one batch of silently missing cost.
	stopWriter()
	<-writerDone
	return err
}
