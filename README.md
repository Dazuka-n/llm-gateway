# llm-gateway — a Go reverse proxy for LLM traffic: auth, Redis token buckets, routing with fallback, circuit breakers, SSE passthrough with token metering

Every LLM call in the portfolio goes through this service. It speaks both the
OpenAI and Anthropic request shapes, authenticates API keys, enforces per-key
request and token budgets with an atomic Redis token bucket, routes each model
to an ordered list of providers with retry, backoff and per-provider circuit
breakers, streams Server-Sent Events through byte-for-byte while reading the
provider's own usage events for billing, caches semantically similar prompts in
Redis vector search, filters prompt injection and PII, and meters cost per key
per model into Postgres. Prometheus metrics and a Grafana dashboard come with it.

## Results

Load test (`make load`): k6 constant-arrival-rate against the bundled mock
upstream, gateway in a 1 vCPU / 256 MB container. Overhead is request duration
minus the `X-Gateway-Upstream-Ms` header. Numbers below are from the latest
committed run; the method is in [infra/k6/README.md](infra/k6/README.md).

| Scenario | Sustained RPS | p50 | p95 | p99 | p99 gateway overhead | Errors | CPU / RSS |
|---|---:|---:|---:|---:|---:|---:|---|
| Non-streaming, 500 RPS target | _pending first run_ | | | | | | |
| Streaming, 50 concurrent streams | | | | | | | |
| Chaos: provider A at 30% failures | | | | | | fallback rate: | |

Grafana dashboard screenshot: `docs/img/grafana-load.png` (see [infra/grafana/README.md](infra/grafana/README.md)).

## Architecture

```mermaid
flowchart LR
    C[Clients<br/>agentic-rag · invoice-extract-ft · anything OpenAI/Anthropic-shaped] -->|Bearer gw_...| GW[Go gateway]
    subgraph GW[Go gateway]
        direction TB
        M1[request id · access log · metrics] --> M2[auth<br/>sha256 key lookup, LRU]
        M2 --> M3[guard<br/>PII redact/block · injection score]
        M3 --> M4[rate limit<br/>Redis Lua token bucket]
        M4 --> M5[idempotency<br/>non-streaming only]
        M5 --> M6[semantic cache<br/>opt-in, Redis vector KNN]
        M6 --> R[router<br/>ordered providers · skip open breakers]
        R --> U[upstream<br/>retry + backoff + jitter]
    end
    U --> A[Anthropic]
    U --> O[OpenAI]
    U --> V[vLLM]
    GW -.-> RD[(Redis Stack)]
    GW -.usage_events batch writer.-> PG[(Postgres)]
    GW -.-> P[Prometheus → Grafana]
```

- **Go, not Python**: goroutines map one-to-one onto streamed connections; a static binary with ~10 MB idle RSS ([ADR-001](docs/adr/001-go-for-the-gateway.md)).
- **State in Redis, stateless service.** The token bucket is a Lua script, so replicas share one quota per key and scaling is "run more replicas" ([ADR-002](docs/adr/002-token-bucket-in-redis.md)).
- **Circuit breaker per provider**, half-open probes, so fallback is immediate when a provider is down ([ADR-003](docs/adr/003-circuit-breaker-per-upstream.md)).
- **SSE passthrough** with token counts read from the provider's own usage events, never a gateway-side tokenizer ([ADR-004](docs/adr/004-sse-passthrough-with-token-counting.md)).
- **Semantic cache** keyed on prompt embeddings in Redis vector search, opt-in per request ([ADR-005](docs/adr/005-semantic-cache-redis-vector.md)).
- **Retries never cross providers**; fallback is the router's job. Idempotency keys dedupe non-streaming replays ([ADR-006](docs/adr/006-retries-backoff-idempotency.md)).

Full design: [docs/architecture.md](docs/architecture.md).

## Demo

```bash
make dev                                   # redis-stack, postgres, migrate, mock upstreams, gateway on :8080
export GW_KEY=$(make -s seed-key)          # creates an API key via /admin/keys
bash scripts/demo.sh                       # streams through the gateway and shows X-Gateway-* headers
```

Point another service at it by setting its Anthropic base URL to `http://localhost:8080` and its API key to the gateway key. The RAG project does exactly that via `AnthropicLLMClient(base_url=...)`.

## Quickstart

```bash
git clone <repo> && cd llm-gateway
cp .env.example .env            # provider keys, MODEL_ROUTES, ADMIN_TOKEN
make dev
make test                       # go test -race ./...
make load                       # k6, needs the compose stack up
```

Full setup, credentials and troubleshooting: [SETUP.md](SETUP.md)

## Key design decisions

1. Go for high-concurrency I/O proxying ([ADR-001](docs/adr/001-go-for-the-gateway.md)).
2. Token bucket in Redis via atomic Lua, not in-process ([ADR-002](docs/adr/002-token-bucket-in-redis.md)).
3. Circuit breaker per upstream with half-open probes ([ADR-003](docs/adr/003-circuit-breaker-per-upstream.md)).
4. SSE passthrough and provider-reported usage for billing ([ADR-004](docs/adr/004-sse-passthrough-with-token-counting.md)).
5. Semantic cache in Redis vector search ([ADR-005](docs/adr/005-semantic-cache-redis-vector.md)).
6. Exponential backoff with jitter and idempotency keys ([ADR-006](docs/adr/006-retries-backoff-idempotency.md)).

## What failed / what I'd do differently

- **Counting tokens in the gateway disagreed with the provider's bill.** Reading the provider's own `usage` events from the stream fixed billing and removed a tokenizer dependency.
- **An in-process rate limiter gave every key N× its quota** the moment there were two replicas. Moved the bucket into a Redis Lua script.
- **Retrying across providers inside the retry loop made the code unreadable.** Split: retries stay within one provider, the router owns fallback and reads breaker state.
- **Charging the token bucket only after the response** let a burst of concurrent requests blow through the quota. Now an estimate is charged up front and reconciled after.
- **Semantic cache false positives** are real. The cache is opt-in per request and the threshold is a measured knob, not a default-on feature.

## Project docs

[architecture.md](docs/architecture.md) · [codebase-guide.md](docs/codebase-guide.md) · [api.md](docs/api.md) · [load-testing.md](docs/load-testing.md) · [ADRs](docs/adr/) · [infra/k6](infra/k6/README.md) · [infra/grafana](infra/grafana/README.md) · [CONTRIBUTING.md](CONTRIBUTING.md)
