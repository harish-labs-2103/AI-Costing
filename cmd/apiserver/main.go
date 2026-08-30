// Command apiserver serves the customer-facing and dashboard query API.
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
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/query"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/clickhouse"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
)

var version = "dev"

func main() {
	configPath := flag.String("config", os.Getenv("AICOST_CONFIG"), "path to a config file")
	flag.Parse()

	if err := run(*configPath); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "apiserver: %v\n", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	cfg.Service = "apiserver"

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

	auth := postgres.NewTenantStore(pg)
	handler := query.NewHandler(query.NewService(ch), log)

	// Query routes are authenticated as a group. Registering the middleware
	// per route is how one new endpoint eventually ships without it.
	queryMux := http.NewServeMux()
	handler.Routes(queryMux)

	mux := http.NewServeMux()
	mux.Handle("/v1/costs/", httpx.Chain(queryMux,
		httpx.Authenticate(auth, httpx.ScopeQuery, log),
	))
	mux.HandleFunc("GET /healthz", httpx.Live())
	mux.HandleFunc("GET /readyz", httpx.Ready(
		httpx.Check{Name: "clickhouse", Probe: ch.Ping},
		httpx.Check{Name: "postgres", Probe: pg.Ping},
	))
	mux.Handle("GET /metrics", metrics.Handler())

	root := httpx.Chain(mux,
		httpx.RequestID(),
		httpx.Recover(log),
		httpx.AccessLog(log),
		httpx.MaxBytes(cfg.HTTP.MaxBodyBytes),
	)

	log.Info("starting", "version", version, "addr", cfg.HTTP.Addr, "config", cfg.Redacted())
	return httpx.Serve(ctx, cfg.HTTP, root, log)
}
