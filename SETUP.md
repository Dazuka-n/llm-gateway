# Setup & Run Guide: llm-gateway

A Go reverse proxy for LLM traffic: API-key auth, Redis token buckets, routing with fallback, circuit breakers, SSE passthrough with provider-reported token metering, semantic cache (Redis Stack vector search), PII/injection guard, Prometheus metrics, Grafana dashboard, k6 load/chaos tests. Stateless, horizontally scalable.

## Prerequisites

| Tool | Version | Why | Install hint |
|------|---------|-----|--------------|
| Go | ≥1.23 (portable toolchain available) | `go.mod` | Portable toolchain at `C:\Users\Office\AppData\Local\Temp\claude\...\scratchpad\gotool\go` or `go install golang.org/dl/go1.23@latest` |
| Docker Desktop + compose | ≥2.20 | Redis Stack, Postgres, mock upstreams, gateway | Docker Desktop installer |
| make | any | Makefile targets | Git for Windows includes it |
| git | ≥2.40 | Version control | Git for Windows |
| k6 | ≥0.50 | Load/chaos tests | `choco install k6` or `winget install k6` |
| golangci-lint | latest | `make lint` | `go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest` |
| gcc (optional) | any | `-race` flag needs it | `choco install mingw` (Windows) or use CI for race builds |

**Windows note**: The portable Go toolchain is at `C:\Users\Office\AppData\Local\Temp\claude\9eae47b682ae1f96\61f07234-b4a5-46e3-aac5-23f806166f83\scratchpad\gotool\go`. Set `GOROOT` to it, add `$GOROOT/bin` to `PATH`, set `GOTOOLCHAIN=local`. `-race` needs gcc (not installed locally); CI runs it.

## Accounts & credentials

| Env var | Where to get it | Plan / scopes | What breaks without it | Approx. cost |
|---------|-----------------|---------------|------------------------|--------------|
| `ANTHROPIC_API_KEY` | https://console.anthropic.com | Messages API | Upstream Anthropic calls (if routed) | Pay-per-token |
| `OPENAI_API_KEY` | https://platform.openai.com | API key | Upstream OpenAI calls (if routed) | Pay-per-token |
| `REDIS_URL` | Local compose or Redis Cloud | Redis Stack (vector search) | Semantic cache disabled | Free local; Redis Cloud paid |
| `DATABASE_URL` | Local compose or managed Postgres | Postgres for keys + metering | Auth and metering fail | Free local |
| `ADMIN_TOKEN` | You choose (random string) | `scripts/create_key.sh` | Cannot create API keys | Free |
| `EMBEDDING_URL` + `EMBEDDING_API_KEY` | e.g. OpenAI embeddings | `text-embedding-3-small` | Semantic cache disabled | Pay-per-token |
| GitHub secrets (CI) | Repo → Settings → Secrets | `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` | CI integration tests | Free |

**No real API keys needed for local dev**: compose includes mock upstreams that simulate Anthropic/OpenAI shapes. Set `ANTHROPIC_BASE_URL` and `OPENAI_BASE_URL` to mock URLs (done in compose).

## Environment variables

From `.env.example` and `internal/config` (full list):

| Variable | Default | Required? | Meaning |
|----------|---------|-----------|---------|
| `LISTEN_ADDR` | `:8080` | no | HTTP listen address |
| `LOG_LEVEL` | `info` | no | `slog` level (debug/info/warn/error) |
| `REDIS_URL` | `redis://localhost:6379/0` | **yes** | Redis Stack (RESP2 for FT.SEARCH) |
| `DATABASE_URL` | `postgres://gateway:gateway@localhost:5432/gateway?sslmode=disable` | **yes** | Postgres for API keys + cost metering |
| `ADMIN_TOKEN` | `dev-admin-token` | **yes** | Bearer token for `/admin/keys` |
| `AUTH_CACHE_TTL` | `60` | no | LRU cache TTL for key lookups (seconds) |
| `AUTH_CACHE_SIZE` | `10000` | no | LRU cache max entries |
| `RATE_LIMIT_FAIL_OPEN` | `false` | no | If Redis down, allow (true) or deny (false) |
| `RATE_LIMIT_DEFAULT_RPM` | `60` | no | Default requests/min per key |
| `RATE_LIMIT_DEFAULT_TPM` | `100000` | no | Default tokens/min per key |
| `RETRY_MAX_ATTEMPTS` | `3` | no | Max retry attempts per upstream |
| `RETRY_BASE_BACKOFF` | `100ms` | no | Initial backoff |
| `RETRY_MAX_BACKOFF` | `2s` | no | Max backoff |
| `BREAKER_FAILURE_THRESHOLD` | `5` | no | Failures before open |
| `BREAKER_OPEN_DURATION` | `30s` | no | Time in open state before half-open |
| `IDEMPOTENCY_TTL` | `24h` | no | Idempotency key TTL |
| `IDEMPOTENCY_MAX_BODY_BYTES` | `1048576` | no | Max body to hash for idempotency |
| `CACHE_ENABLED` | (from `EMBEDDING_URL`) | no | Semantic cache on if embedding URL set |
| `EMBEDDING_URL` | (empty) | no | OpenAI-compatible embeddings endpoint |
| `EMBEDDING_MODEL` | `text-embedding-3-small` | no | Embedding model name |
| `EMBEDDING_API_KEY` | (empty) | no | API key for embedding service |
| `EMBEDDING_DIM` | `1536` | no | Embedding dimensions |
| `CACHE_SIMILARITY_THRESHOLD` | `0.95` | no | Cosine similarity threshold |
| `CACHE_TTL` | `24h` | no | Cache entry TTL |
| `GUARD_PII_MODE` | `redact` | no | `off` \| `redact` \| `block` |
| `GUARD_INJECTION_MODE` | `block` | no | `off` \| `block` |
| `GUARD_INJECTION_THRESHOLD` | `0.8` | no | Injection score threshold |
| `METER_FLUSH_INTERVAL` | `10s` | no | Meter batch flush interval |
| `METER_BATCH_SIZE` | `100` | no | Meter batch size |
| `METER_BUFFER` | `1000` | no | Meter channel buffer |
| `PRICES_JSON` | (embedded defaults) | no | JSON pricing map (model → in/out $/Mtok) |
| `UPSTREAM_TIMEOUT` | `60s` | no | Per-attempt upstream timeout |
| `SHUTDOWN_TIMEOUT` | `30s` | no | Graceful shutdown wait |
| `MAX_BODY_BYTES` | `10485760` | no | Max request body (10 MB) |
| `READ_HEADER_TIMEOUT` | `10s` | no | HTTP server ReadHeaderTimeout |
| `MODEL_ROUTES` | (JSON, see below) | **yes** | Routing table: model → ordered providers |

### `MODEL_ROUTES` JSON structure

```json
{
  "claude-sonnet-5-5": [
    {"name": "anthropic", "shape": "anthropic", "base_url": "https://api.anthropic.com", "api_key": "sk-ant-..."},
    {"name": "openai", "shape": "openai", "base_url": "https://api.openai.com/v1", "api_key": "sk-..."}
  ],
  "gpt-4o": [
    {"name": "openai", "shape": "openai", "base_url": "https://api.openai.com/v1", "api_key": "sk-..."},
    {"name": "anthropic", "shape": "anthropic", "base_url": "https://api.anthropic.com", "api_key": "sk-ant-..."}
  ]
}
```

In compose, this is set to point at the mock upstreams:
```bash
ANTHROPIC_BASE_URL=http://mock-upstream:9000
OPENAI_BASE_URL=http://mock-upstream-b:9000
```

> `.env.example` is committed; `.env` is **never** committed. Copy and fill.

## Local development (step by step)

```bash
# 1. Clone & enter
git clone <your-fork> llm-gateway && cd llm-gateway

# 2. Environment
cp .env.example .env
# For local dev with mocks: no edits needed (compose sets ANTHROPIC_BASE_URL/OPENAI_BASE_URL)
# For real providers: add ANTHROPIC_API_KEY, OPENAI_API_KEY, and MODEL_ROUTES JSON

# 3. Start stack (Redis Stack, Postgres, migrate, mock upstreams, gateway)
make dev
# or: docker compose -f infra/docker/compose.yml up --build
# Add observability: make dev PROFILE=--profile observability

# Wait for healthcheck
curl -sf localhost:8080/healthz

# 4. Create an API key
export ADMIN_TOKEN=dev-admin-token
export GATEWAY_URL=http://localhost:8080
export GW_KEY=$(make -s seed-key)
# Or manually:
# scripts/create_key.sh dev 600 1000000
echo "Gateway key: $GW_KEY"

# 5. Smoke test
# OpenAI-shaped chat completion
curl -s localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"Say hi"}]}' | jq

# Anthropic-shaped messages
curl -s localhost:8080/v1/messages \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-sonnet-5-5","max_tokens":64,"messages":[{"role":"user","content":"Say hi"}]}' | jq

# Streaming (SSE)
curl -N localhost:8080/v1/messages \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-sonnet-5-5","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Count to 5"}]}'

# Idempotency (second call replays, X-Gateway-Idempotent-Replay: true)
for i in 1 2; do
  curl -s -o /dev/null -D - localhost:8080/v1/chat/completions \
    -H "Authorization: Bearer $GW_KEY" \
    -H "Idempotency-Key: demo-key" \
    -H "Content-Type: application/json" \
    -d '{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"Say hi"}]}' \
    | grep -iE '^(HTTP|X-Gateway-)'
done

# Metrics
curl -s localhost:8080/metrics | grep gateway_

# 6. Run demo script (shows headers and SSE frames)
bash scripts/demo.sh
```

### Response headers to verify

| Header | Meaning |
|--------|---------|
| `X-Gateway-Provider` | Which upstream served the request |
| `X-Gateway-Attempts` | How many attempts (retries + fallbacks) |
| `X-Gateway-Upstream-Ms` | Upstream latency (excludes gateway overhead) |
| `X-Gateway-Idempotent-Replay` | `true` if response was replayed from idempotency store |
| `X-Gateway-Cache` | `hit` \| `miss` \| `bypass` for semantic cache |

## Running tests

| Command | What it runs | Needs |
|---------|--------------|-------|
| `make test` | `go test -race ./...` (unit + race detector) | Go, portable toolchain |
| `make test-integration` | `go test -race -tags integration ./test/...` | Docker (testcontainers) |
| `make lint` | `golangci-lint run ./...` + `gofmt` check | golangci-lint |
| `make fmt` | `gofmt -w .` + `goimports` | Go |

**Note on `-race`**: Needs gcc. The portable Go toolchain on this Windows machine lacks gcc. Run `make test` on Linux/CI for race detection. Locally you can skip `-race`: `go test ./...`.

## Load and chaos testing

```bash
# 1. Ensure stack is up (make dev)
# 2. Create a key with high limits
export GW_KEY=$(make -s seed-key)   # uses ADMIN_TOKEN=dev-admin-token

# 3. Load test (500 RPS non-streaming, 50 VUs streaming for 2 min)
make load
# == k6 run --summary-export=k6-load.json infra/k6/load.js
# Env: BASE_URL (http://localhost:8080), GW_KEY (required), RPS, DURATION, STREAM_VUS, MODEL

# 4. Chaos test (provider A at 30% failures)
make chaos
# == MOCK_FAIL_RATE=0.3 compose up -d mock-upstream && k6 run infra/k6/chaos.js
# Outputs fallback rate, error rate
```

### k6 scripts

| Script | Purpose | Key metrics |
|--------|---------|-------------|
| `infra/k6/load.js` | Constant-arrival-rate 500 RPS + 50 streaming VUs | `gateway_overhead_ms` (p99 < 15ms), `http_req_duration` (p99 < 250ms), `http_req_failed` (<1%) |
| `infra/k6/chaos.js` | Same load with `MOCK_FAIL_RATE=0.3` on provider A | Fallback rate, error rate, breaker recovery |

### Grafana dashboard

```bash
make dev PROFILE=--profile observability
# Prometheus: http://localhost:9090
# Grafana:    http://localhost:3000 (admin/admin, anonymous admin enabled)
# Dashboard: "LLM Gateway" (provisioned from infra/grafana/dashboards/)
```

Key panels: request rate by provider, p50/p95/p99 latency, overhead, cache hit rate, breaker state, token usage by model/key.

## Running in Docker (full stack)

```bash
docker compose -f infra/docker/compose.yml up --build

# Services:
# redis:          6379 (Redis Stack - vector search for semantic cache)
# postgres:       5432
# migrate:        runs once, exits
# mock-upstream:  9000 (provider A, FAIL_RATE configurable)
# mock-upstream-b:9001 (provider B, healthy)
# gateway:        8080
# prometheus:     9090 (observability profile)
# grafana:        3000 (observability profile)

# Volumes: none persistent (demo data only)
```

### Rebuild gateway only

```bash
docker compose -f infra/docker/compose.yml build gateway
docker compose -f infra/docker/compose.yml up -d gateway
```

## Deployment

### Dockerfile notes

- Multi-stage: `builder` (CGO_ENABLED=0, static) → `distroless` (gcr.io/distroless/static-debian12)
- Binary: `bin/gateway` (~10 MB)
- Non-root user
- Healthcheck: stdlib HTTP GET `/healthz`
- Resource limits in compose: 1 vCPU, 256 MB (load numbers quoted for this)

### Production requirements

| Component | Local (compose) | Production needs |
|-----------|-----------------|------------------|
| Redis | Redis Stack (vector search) | Managed Redis with Redis Stack module (Redis Cloud, AWS ElastiCache with Redis Stack, etc.) |
| Postgres | postgres:16 | Managed Postgres (RDS, Cloud SQL, Neon) with sslmode=require |
| Secrets | `.env` file | Vault / AWS Secrets Manager / Doppler; inject at deploy |
| TLS | None (HTTP) | Terminate at load balancer / reverse proxy (Caddy, Traefik, ALB) |
| Scaling | Single replica | Stateless → horizontal scaling; Redis token bucket handles quota sharing |
| Observability | Prometheus + Grafana in compose | Managed Prometheus/Grafana or CloudWatch/Datadog; scrape `/metrics` |
| Upstreams | Mock servers | Real Anthropic, OpenAI, vLLM endpoints in `MODEL_ROUTES` |

### Environment-specific notes

- `RATE_LIMIT_FAIL_OPEN=true` in prod if you prefer availability over strict quota during Redis outage.
- `EMBEDDING_URL` must point to an OpenAI-compatible embeddings endpoint (e.g. `https://api.openai.com/v1` with `EMBEDDING_API_KEY`) for semantic cache to work.
- `PRICES_JSON` should be updated to current provider pricing for accurate metering.
- `ADMIN_TOKEN` must be a strong random string (not the dev default).

## CI/CD

Workflows in `.github/workflows/`:
- `ci.yml` — on push/PR: `golangci-lint` → `go test -race ./...` → `go build` → Docker build

**Required GitHub repository secrets** (for integration tests with real providers):
| Secret | Used by |
|--------|---------|
| `ANTHROPIC_API_KEY` | Integration tests against real Anthropic |
| `OPENAI_API_KEY` | Integration tests against real OpenAI |

## Troubleshooting

| Problem | Cause | Fix |
|---------|-------|-----|
| `FT.SEARCH` unknown command | Redis is not Redis Stack (no vector search module) | Use `redis/redis-stack-server:7.4.0-v1` image; regular Redis lacks FT.SEARCH |
| `RESP3` errors on `FT.SEARCH` | go-redis defaults to RESP3; vector search needs RESP2 | `redis.ParseURL` then `ropt.Protocol = 2` (done in `cmd/gateway/main.go`) |
| Migrations not applied: "relation does not exist" | `migrate` service didn't run or failed | `make migrate-up` or `docker compose run --rm migrate` |
| 401 "invalid key" | Key not in DB or hash mismatch | Key is stored as SHA-256 hash; `scripts/create_key.sh` returns raw key only once |
| Breaker stuck open | Half-open probe failing | Check `gateway_breaker_state` metric; `BREAKER_OPEN_DURATION` controls auto-recovery |
| SSE buffering behind proxy | Nginx/Caddy buffers SSE | Disable buffering: `proxy_buffering off` (nginx) or `flush_interval -1` (Caddy) |
| Idempotency key collision | Same key used for different requests | Keys include method+path+body hash; ensure clients generate unique keys per request |
| Windows `go test -race` fails | gcc not installed | Skip `-race` locally (`go test ./...`); CI runs with race |
| Port 8080 / 6379 / 5432 in use | Another service | `docker compose down` other stacks; change compose ports |
| `make load` "GW_KEY env is required" | `make seed-key` not run or `ADMIN_TOKEN` wrong | `export ADMIN_TOKEN=dev-admin-token && export GW_KEY=$(make -s seed-key)` |
| Cache always "bypass" | `EMBEDDING_URL` empty | Set `EMBEDDING_URL` and `EMBEDDING_API_KEY` to enable cache |
| Mock upstream returns 500 | `FAIL_RATE` env var | `MOCK_FAIL_RATE=0` for healthy mock; chaos test sets 0.3 |

## Make targets reference

| Target | Description |
|--------|-------------|
| `dev` | `docker compose -f infra/docker/compose.yml up --build` (add `PROFILE=--profile observability` for prom/grafana) |
| `down` | `docker compose -f infra/docker/compose.yml down -v` |
| `build` | `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/gateway ./cmd/gateway` |
| `test` | `go test -race ./...` |
| `test-integration` | `go test -race -tags integration ./test/...` (needs Docker) |
| `lint` | `golangci-lint run ./...` + `gofmt` check |
| `fmt` | `gofmt -w .` + `goimports` |
| `load` | `k6 run --summary-export=k6-load.json infra/k6/load.js` (needs stack up + GW_KEY) |
| `chaos` | Chaos test with 30% failure rate on provider A |
| `migrate-up` | `docker compose run --rm migrate` (applies migrations) |
| `seed-key` | Creates dev key via admin endpoint, prints raw key only |

---

Full setup, credentials and troubleshooting: [SETUP.md](SETUP.md)