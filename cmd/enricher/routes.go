package main

import (
	"log/slog"
	"net/http"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
	"github.com/harish-labs-2103/AI-Costing/internal/enricher"
	"github.com/harish-labs-2103/AI-Costing/internal/httpx"
	"github.com/harish-labs-2103/AI-Costing/internal/observability"
	"github.com/harish-labs-2103/AI-Costing/internal/score"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/clickhouse"
	"github.com/harish-labs-2103/AI-Costing/internal/storage/postgres"
)

// routes assembles the enricher's HTTP surface.
//
// Split out of main so that main stays short enough to read in one screen —
// the file is wiring, and wiring that scrolls stops being reviewable. There is
// no logic here: every decision is which handler sits behind which middleware.
func routes(
	cfg config.Config,
	svc *enricher.Service,
	ch *clickhouse.Client,
	pg *postgres.Client,
	log *slog.Logger,
	metrics *observability.Metrics,
) http.Handler {
	// Everything under /v1 is customer ingest and shares one scope check.
	// Registering auth per route is how one new endpoint eventually ships
	// without it.
	ingest := http.NewServeMux()
	ingest.HandleFunc("POST /v1/traces", enricher.NewReceiver(svc, log, metrics).Handler())
	score.NewHandler(score.NewService(ch, log), log).IngestRoutes(ingest)

	mux := http.NewServeMux()
	mux.Handle("/v1/", httpx.Chain(ingest,
		httpx.MaxBytes(cfg.HTTP.MaxBodyBytes),
		httpx.Authenticate(postgres.NewTenantStore(pg), httpx.ScopeIngest, log),
	))

	// Health is deliberately outside the auth chain: a load balancer has no
	// API key, and /readyz failing closed on authentication would take the
	// service out of rotation for a reason unrelated to its health.
	mux.HandleFunc("GET /healthz", httpx.Live())
	mux.HandleFunc("GET /readyz", httpx.Ready(
		httpx.Check{Name: "clickhouse", Probe: ch.Ping},
		httpx.Check{Name: "postgres", Probe: pg.Ping},
	))

	return httpx.Chain(mux, httpx.RequestID(), httpx.Recover(log), httpx.AccessLog(log))
}
