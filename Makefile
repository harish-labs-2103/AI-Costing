# One entry point for everything a developer or CI runs.
#
# Every target here works from a clean checkout with nothing installed but Go,
# Docker and Node. A README instruction that is not also a make target rots
# within a month.

GO       ?= go
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)
COMPOSE  := docker compose -f deploy/compose/docker-compose.dev.yml

BIN := bin
CMDS := enricher apiserver migrate

.DEFAULT_GOAL := help

## help: list targets
help:
	@grep -hE '^##' $(MAKEFILE_LIST) | sed 's/## //' | awk -F':' '{printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}'

## build: compile every binary
build: $(addprefix $(BIN)/,$(CMDS))

$(BIN)/%:
	@mkdir -p $(BIN)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $@ ./cmd/$*

## test: unit tests, race detector on
test:
	$(GO) test -race -count=1 ./...

## test-integration: tests that need Docker (Testcontainers)
test-integration:
	$(GO) test -race -count=1 -tags=integration -timeout=15m ./internal/storage/... ./test/integration/...

## cover: unit tests with a coverage report
cover:
	$(GO) test -count=1 -coverprofile=coverage.out -covermode=atomic ./...
	$(GO) tool cover -func=coverage.out | tail -1

## lint: golangci-lint, including the import boundary rules
lint:
	golangci-lint run ./...

## fmt: format and tidy
fmt:
	$(GO) fmt ./...
	$(GO) mod tidy

## vet: go vet, integration build tag included
vet:
	$(GO) vet ./...
	$(GO) vet -tags=integration ./...

## check: what CI runs
check: fmt vet lint test sdk-test

## dev: bring up the whole local stack
dev:
	$(COMPOSE) up --build -d
	@echo
	@echo "  dashboard   http://localhost:3000"
	@echo "  query api   http://localhost:8081"
	@echo "  otlp intake http://localhost:4318 (collector) / :8080 (enricher)"
	@echo "  ingest key  dev-ingest-key"
	@echo "  query key   dev-query-key"

## dev-logs: follow the stack
dev-logs:
	$(COMPOSE) logs -f enricher apiserver

## dev-down: stop the stack, keep the data
dev-down:
	$(COMPOSE) down

## dev-clean: stop the stack and delete the volumes
dev-clean:
	$(COMPOSE) down -v

## migrate: apply migrations against the local stack
migrate: $(BIN)/migrate
	AICOST_POSTGRES_DSN=postgres://aicost:aicost@localhost:5432/aicost?sslmode=disable \
	AICOST_CLICKHOUSE_ADDRS=localhost:9000 \
	$(BIN)/migrate -seed-dev-tenant

## seed: send a handful of spans to the local stack
seed:
	@./scripts/seed-spans.sh

## sdk-test: Python SDK suite
sdk-test:
	cd sdk/python && python -m pytest -q

## sdk-build: build the Python wheel
sdk-build:
	cd sdk/python && python -m build

## web-build: type-check and build the dashboard
web-build:
	cd web && npm ci && npm run typecheck && npm run build

## generate: regenerate the dashboard API client from the OpenAPI spec
generate:
	cd web && npm run generate:api

## clean: remove build artefacts
clean:
	rm -rf $(BIN) coverage.out

.PHONY: help build test test-integration cover lint fmt vet check dev dev-logs \
        dev-down dev-clean migrate seed sdk-test sdk-build web-build generate clean
