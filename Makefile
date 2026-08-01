GO      ?= go
COMPOSE ?= docker compose -f infra/docker/compose.yml
K6      ?= k6
GATEWAY_URL ?= http://localhost:8080
ADMIN_TOKEN ?= dev-admin-token

.PHONY: dev down build test test-integration lint fmt load chaos migrate-up seed-key

dev: ## compose up everything (add observability: make dev PROFILE=--profile observability)
	$(COMPOSE) $(PROFILE) up --build

down:
	$(COMPOSE) down -v

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o bin/gateway ./cmd/gateway

test:
	$(GO) test -race ./...

test-integration:
	$(GO) test -race -tags integration ./test/...

lint:
	golangci-lint run ./...
	@test -z "$$(gofmt -l . | tee /dev/stderr)" || (echo "gofmt: files need formatting" && exit 1)

fmt:
	gofmt -w .
	$(GO) run golang.org/x/tools/cmd/goimports@latest -w .

load:
	$(K6) run --summary-export=k6-load.json infra/k6/load.js

chaos:
	MOCK_FAIL_RATE=0.3 $(COMPOSE) up -d --force-recreate mock-upstream
	$(K6) run --summary-export=k6-chaos.json infra/k6/chaos.js
	MOCK_FAIL_RATE=0 $(COMPOSE) up -d --force-recreate mock-upstream

migrate-up:
	$(COMPOSE) run --rm migrate

seed-key: ## create a dev key and print only the raw key (export GW_KEY=$$(make -s seed-key))
	@ADMIN_TOKEN=$(ADMIN_TOKEN) GATEWAY_URL=$(GATEWAY_URL) scripts/create_key.sh dev 6000 1000000 | sed -n 's/.*"key":"\([^"]*\)".*/\1/p'
