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

## check-versions: go.mod and the Dockerfiles must name the same Go version
check-versions:
	@./scripts/check-versions.sh

## check-web-dates: dashboard date formatting must not depend on the runtime's timezone
check-web-dates:
	@./scripts/check-web-dates.sh

## vet: go vet, integration build tag included
vet:
	$(GO) vet ./...
	$(GO) vet -tags=integration ./...

## check: what CI runs
check: check-versions check-web-dates fmt vet lint test sdk-test

## dev: bring up the whole local stack
dev:
	$(COMPOSE) up --build -d
	@echo
	@echo "  dashboard   http://localhost:13000"
	@echo "  query api   http://localhost:18081"
	@echo "  otlp intake http://localhost:14318 (collector) / :18080 (enricher)"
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
	AICOST_POSTGRES_DSN=postgres://aicost:aicost@localhost:15432/aicost?sslmode=disable \
	AICOST_CLICKHOUSE_ADDRS=localhost:19000 \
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

## build-production: static binaries + the Next.js standalone bundle
build-production:
	@./scripts/build-production.sh

## prod-migrate: apply the schema using the PM2 environment file
prod-migrate: $(BIN)/migrate
	@set -a; [ -f deploy/pm2/.env.production ] && . deploy/pm2/.env.production; set +a; \
	 AICOST_ENV=$${AICOST_ENV:-production} $(BIN)/migrate

## pm2-start: first run on a host
pm2-start:
	pm2 start deploy/pm2/ecosystem.config.js

## pm2-reload: deploy a new build (zero downtime for the dashboard only)
pm2-reload:
	pm2 reload deploy/pm2/ecosystem.config.js --update-env

## pm2-stop: stop every process, respecting the drain windows
pm2-stop:
	pm2 stop deploy/pm2/ecosystem.config.js

## pm2-status: what is running
pm2-status:
	pm2 status

## pm2-logs: follow the services
pm2-logs:
	pm2 logs aicost-enricher aicost-apiserver aicost-web --lines 100

## pm2-persist: survive a host reboot
pm2-persist:
	pm2 save
	@echo "run the command printed by 'pm2 startup' once, as root, to install the boot unit"

## pm2-logrotate: install and configure log rotation
pm2-logrotate:
	pm2 install pm2-logrotate
	pm2 set pm2-logrotate:max_size 100M
	pm2 set pm2-logrotate:retain 14
	pm2 set pm2-logrotate:compress true

## clean: remove build artefacts
clean:
	rm -rf $(BIN) coverage.out

.PHONY: help build test test-integration cover lint fmt vet check check-versions \
        check-web-dates dev dev-logs \
        dev-down dev-clean migrate seed sdk-test sdk-build web-build generate \
        build-production prod-migrate pm2-start pm2-reload pm2-stop pm2-status \
        pm2-logs pm2-persist pm2-logrotate clean
