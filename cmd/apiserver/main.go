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
	"github.com/harish-labs-2103/AI-Costing/internal/pricing"
	"github.com/harish-labs-2103/AI-Costing/internal/query"
	"github.com/harish-labs-2103/AI-Costing/internal/ratecard"
	"github.com/harish-labs-2103/AI-Costing/internal/score"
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

	go observability.ServeMetrics(ctx, cfg.Telemetry.MetricsAddr, metrics, log)

	auth := postgres.NewTenantStore(pg)

	// The rate card is loaded here too: the admin surface refreshes it after a
	// write so a corrected price takes effect immediately rather than at the
	// next TTL.
	cache := pricing.NewCache(postgres.NewPriceRepository(pg), cfg.Pricing.RefreshInterval.D(), log)
	if err := cache.Refresh(ctx); err != nil {
		return fmt.Errorf("initial rate card load: %w", err)
	}
	go cache.Run(ctx)

	// Routes are authenticated as a group, per scope. Registering the
	// middleware per route is how one new endpoint eventually ships without it.
	queryMux := http.NewServeMux()
	query.NewHandler(query.NewService(ch), log).Routes(queryMux)
	score.NewHandler(score.NewService(ch, log), log).QueryRoutes(queryMux)

	adminMux := http.NewServeMux()
	ratecard.NewHandler(ratecard.NewService(postgres.NewPriceRepository(pg), cache), log).Routes(adminMux)

	mux := http.NewServeMux()
	readable := httpx.Chain(queryMux, httpx.Authenticate(auth, httpx.ScopeQuery, log))
	mux.Handle("/v1/costs/", readable)
	mux.Handle("/v1/quality/", readable)
	// Rate card writes need an admin key: an ingest key is deployed into
	// customer applications, and repricing is not something those should do.
	mux.Handle("/v1/pricing", httpx.Chain(adminMux,
		httpx.Authenticate(auth, httpx.ScopeAdmin, log),
	))
	mux.HandleFunc("GET /healthz", httpx.Live())
	mux.HandleFunc("GET /readyz", httpx.Ready(
		httpx.Check{Name: "clickhouse", Probe: ch.Ping},
		httpx.Check{Name: "postgres", Probe: pg.Ping},
	))

	root := httpx.Chain(mux,
		httpx.RequestID(),
		httpx.Recover(log),
		httpx.AccessLog(log),
		httpx.MaxBytes(cfg.HTTP.MaxBodyBytes),
	)

	log.Info("starting", "version", version, "addr", cfg.HTTP.Addr, "config", cfg.Redacted())
	return httpx.Serve(ctx, cfg.HTTP, root, log)
}
