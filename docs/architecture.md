# Architecture

llm-gateway is a Go reverse proxy that sits between OpenAI/Anthropic-shaped clients and LLM providers. This document describes what the code in `cmd/` and `internal/` actually does; identifiers, env names and header names are the real ones. Defaults quoted here come from `internal/config/config.go`.

## 1. System context

```mermaid
flowchart LR
    C[Clients<br/>OpenAI or Anthropic SDKs<br/>Bearer gw_... key] -->|POST /v1/chat/completions<br/>POST /v1/messages| GW[llm-gateway]
    OP[Operator] -->|POST /admin/keys<br/>GET /admin/keys/:id/usage<br/>Bearer ADMIN_TOKEN| GW
    GW --> A[api.anthropic.com]
    GW --> O[api.openai.com]
    GW --> V[vLLM, OpenAI-compatible]
    GW -.optional.-> E[Embedding endpoint<br/>EMBEDDING_URL]
    GW --> R[(Redis Stack)]
    GW --> P[(Postgres)]
    PR[Prometheus] -->|GET /metrics| GW
```

The gateway owns four concerns clients should not: who may call (API keys), how much (per-key request and token buckets), where to send it (model to provider routing with retry, breakers and fallback), and what it cost (usage rows per request). Everything else passes through, including the provider's SSE bytes.

## 2. Container view

```mermaid
flowchart TB
    subgraph compose["infra/docker/compose.yml"]
        GW["gateway<br/>distroless static binary<br/>1 vCPU / 256 MB limit<br/>:8080"]
        RS["redis<br/>redis/redis-stack-server:7.4.0-v1<br/>rate limit buckets, idempotency, cache_idx"]
        PG["postgres:16-alpine<br/>api_keys, usage_events"]
        MG["migrate/migrate:v4.18.1<br/>runs migrations/*.sql once"]
        MA["mock-upstream (mock-a)<br/>python, :9000<br/>FAIL_RATE from MOCK_FAIL_RATE"]
        MB["mock-upstream-b (mock-b)<br/>:9001, FAIL_RATE=0"]
        PM["prometheus:v2.55.1<br/>profile: observability"]
        GF["grafana:11.3.0<br/>profile: observability<br/>dashboards/llm-gateway.json"]
    end
    GW --> RS
    GW --> PG
    MG --> PG
    GW -->|ANTHROPIC_BASE_URL| MA
    GW -->|OPENAI_BASE_URL| MB
    PM -->|scrape 5s| GW
    GF --> PM
```

In compose the gateway's `ANTHROPIC_BASE_URL` points at `mock-upstream` and `OPENAI_BASE_URL` at `mock-upstream-b`, so the default `MODEL_ROUTES` from `.env.example` (`claude-sonnet-5-5: [anthropic, openai]`) means "primary mock-a, fallback mock-b". `make chaos` restarts mock-a with `FAIL_RATE=0.3` and expects `X-Gateway-Provider` to flip to `openai`.

Outside compose the same binary runs anywhere: it needs only `REDIS_URL`, `DATABASE_URL`, `ADMIN_TOKEN`, provider keys and `MODEL_ROUTES`.

## 3. Request pipeline

`internal/server/server.go` mounts one chi router. Three middlewares wrap every route; five more wrap only the two proxied endpoints.

```mermaid
flowchart TD
    A["1. requestID<br/>server/middleware.go<br/>honour or mint X-Request-ID, create per-request state"] --> B["2. accessLog<br/>server/middleware.go<br/>one slog JSON line after the handler"]
    B --> C["3. metrics<br/>server/middleware.go<br/>gateway_requests_total, 3 latency histograms"]
    C --> H{path}
    H -->|/healthz /readyz /metrics| HZ[health handlers]
    H -->|/admin/*| AD["adminAuth<br/>server/admin.go<br/>constant-time ADMIN_TOKEN compare"]
    H -->|/v1/*| D["4. authenticate<br/>server/middleware.go + internal/auth<br/>gw_ prefix, sha256, TTL+LRU cache, api_keys"]
    D --> E["5. guardBody<br/>server/middleware.go + internal/guard<br/>MaxBytesReader, parseInfo, PII redact/block, injection score"]
    E --> F["6. rateLimit<br/>server/middleware.go + internal/ratelimit<br/>bucket.lua: 1 request + body/4 tokens; adjust.lua after"]
    F --> G["7. idempotent<br/>server/middleware.go + internal/idempotency<br/>non-streaming only, idem:{key_id}:{Idempotency-Key}"]
    G --> I["8. cached<br/>server/middleware.go + internal/cache<br/>X-Gateway-Cache: true, non-streaming, FT.SEARCH KNN 1"]
    I --> J["9. handleChat<br/>server/handlers.go<br/>router.Route, copy headers, stream.Copy or TranslateResponse, finish()"]
    J --> K["internal/router<br/>ordered candidates, skip open breakers, skip cross-shape when streaming"]
    K --> L["internal/upstream<br/>Prepare (translate, include_usage), retry with full jitter"]
    L --> M[provider]
```

Order matters in three places:

- Guard runs before the rate limiter, so a blocked request never spends quota.
- The rate limiter charges before idempotency and cache, so replays and cache hits cost one request token; both paths report zero usage, so the body token estimate is refunded on reconcile.
- `idempotent` and `cached` write the response themselves on a hit and return without calling `finish()`, so hits and replays produce an access log line and a `gateway_requests_total` sample (provider label `replay` or `cache`) but no `usage_events` row and no token or cost metrics.

### 3a. Streaming request with retry, then fallback

Scenario: `MODEL_ROUTES={"m":["anthropic","vllm"]}`, client posts to `/v1/messages` with `stream: true`. Note that vllm is OpenAI-shaped, so for a streaming Anthropic-shaped request the router would skip it; the diagram therefore uses a second Anthropic-shaped provider to show the fallback path. With the real `.env.example` routes, a streaming request has exactly one same-shape candidate.

```mermaid
sequenceDiagram
    participant C as Client
    participant S as server.handleChat
    participant R as router.Route
    participant BA as breaker[A]
    participant PA as upstream A
    participant BB as breaker[B]
    participant PB as upstream B

    C->>S: POST /v1/messages stream=true
    S->>R: Route(req)
    R->>BA: Allow()
    BA-->>R: true
    R->>PA: Do(req)
    PA->>PA: attempt 1: 529, drain, sleep Backoff(0)
    PA->>PA: attempt 2: 503, drain, sleep Backoff(1)
    PA->>PA: attempt 3: connection reset
    PA-->>R: nil, 3, ErrUnavailable
    R->>BA: Failure() (one failure per exhausted round)
    R->>BB: Allow()
    BB-->>R: true
    R->>PB: Do(req)
    PB-->>R: 200 text/event-stream, 1 attempt
    R->>BB: Success()
    R-->>S: Result{Provider:B, Attempts:4}
    S->>C: 200, X-Gateway-Provider: B, X-Gateway-Attempts: 4, X-Gateway-Upstream-Ms, X-Request-ID
    loop every SSE frame
        PB-->>S: frame
        S->>C: frame, Flush()
        S->>S: parser.Feed(frame)
    end
    S->>S: parser.Usage() -> input, output, ok
    S->>S: finish(): meter.Record, gateway_tokens_total, gateway_cost_usd_total
    S->>S: rateLimit middleware: Reconcile(est, actual) via adjust.lua
```

`X-Gateway-Upstream-Ms` is set when headers are written, so for a stream it covers time to first byte, not the whole stream. The access log and `gateway_upstream_duration_seconds` use the final value measured after `stream.Copy` returns.

### 3b. Rate-limited request

```mermaid
sequenceDiagram
    participant C as Client
    participant M as server.rateLimit
    participant L as ratelimit.Limiter
    participant RD as Redis (bucket.lua)
    participant H as handleChat

    C->>M: request body (N bytes)
    M->>M: est = max(1, N/4)
    M->>L: Allow(keyID, Limits{RPM,TPM}, est)
    L->>RD: EVALSHA bucket.lua<br/>KEYS rl:{id}:requests rl:{id}:tokens<br/>ARGV rpm/60000, rpm, 1, tpm/60000, tpm, est, now_ms, 120000
    RD->>RD: refill both, check requests then tokens
    alt either bucket short
        RD-->>L: {0, retry_after_ms, "requests"|"tokens"}
        L-->>M: Decision{Allowed:false, RetryAfter, Limit}
        M->>C: 429 rate_limit_error, Retry-After: ceil(seconds)
    else both ok
        RD->>RD: subtract both, HSET tokens/last, PEXPIRE
        RD-->>L: {1, 0, ""}
        M->>H: next
        H-->>M: usage.ok, input+output = actual
        M->>L: Reconcile(est, actual)
        L->>RD: EVALSHA adjust.lua KEYS rl:{id}:tokens ARGV est-actual, tpm
    end
```

Either both buckets are charged or neither is. The reconcile is skipped when the upstream never reported usage (`usage.ok == false`); the estimate stays charged, which errs on the safe side.

### 3c. Idempotent replay and semantic cache hit

```mermaid
sequenceDiagram
    participant C as Client
    participant I as server.idempotent
    participant K as server.cached
    participant RD as Redis
    participant H as handleChat

    Note over C,H: First call, Idempotency-Key: k1, X-Gateway-Cache: true
    C->>I: POST /v1/chat/completions
    I->>RD: GET idem:{key_id}:k1
    RD-->>I: nil
    I->>K: next (wrapped in recorder)
    K->>RD: FT.SEARCH cache_idx "@model:{m}=>[KNN 1 @vec $v AS score]"
    RD-->>K: no doc or 1-distance < CACHE_SIMILARITY_THRESHOLD
    K->>H: next (wrapped in recorder), X-Gateway-Cache: miss
    H-->>K: 200 JSON body
    K->>RD: HSET cache:{uuid} model vec resp, EXPIRE CACHE_TTL
    K-->>I: 200 body
    I->>RD: SET idem:{key_id}:k1 {status,headers,body} EX IDEMPOTENCY_TTL
    I-->>C: 200

    Note over C,H: Replay with the same key
    C->>I: POST, Idempotency-Key: k1
    I->>RD: GET idem:{key_id}:k1
    RD-->>I: stored
    I-->>C: stored status + Content-Type, X-Gateway-Provider, X-Gateway-Attempts, X-Gateway-Upstream-Ms<br/>plus X-Gateway-Idempotent-Replay: true

    Note over C,H: Paraphrase, new Idempotency-Key, X-Gateway-Cache: true
    C->>K: POST (through idempotent, miss)
    K->>RD: embed last user message, FT.SEARCH KNN 1
    RD-->>K: distance d with 1-d >= threshold
    K-->>C: 200 cached body, X-Gateway-Cache: hit, X-Gateway-Provider: cache, X-Gateway-Upstream-Ms: 0
```

Both stores are keyed per API key (`idem:{key_id}:...`) or per model (`@model` TAG filter), so one tenant cannot replay another's response.

## 4. Token bucket maths

`internal/ratelimit/bucket.go` is the Go mirror of `bucket.lua`; unit tests cover the Go, integration tests the Lua. Per key there are two hashes, `rl:{key_id}:requests` and `rl:{key_id}:tokens`, each with fields `tokens` and `last` (ms).

For a bucket with per-minute limit `L`:

```
rate      = L / 60000            tokens per millisecond (perMinuteRate)
burst     = L                    a fresh bucket starts full with one minute's budget
elapsed   = max(0, now_ms - last)
available = min(burst, tokens + elapsed * rate)      (fresh bucket: burst)

allowed   = available >= cost
remaining = available - cost
retry_ms  = ceil((cost - available) / rate)          when refused
```

Costs: the requests bucket is charged `requestCost = 1`; the tokens bucket is charged `EstimateTokens(body) = max(1, len(body) / 4)`. The script checks requests first, then tokens, and the returned `which` names the exhausted bucket. Both hashes get `PEXPIRE 120000` (`bucketTTL`), long enough that an expired bucket and a fully refilled one are indistinguishable.

`adjust.lua` reconciles: `tokens = min(burst, tokens + (estimated - actual))`. A positive delta refunds, a negative delta charges. The bucket may go negative (debt) and is paid back by later refills, so a request can overshoot its budget by one under-estimate; ADR-002 accepts that. If the hash has already expired the script returns 0 and does nothing.

One difference between the two implementations: when `rate <= 0` the Go `take` returns `math.MaxInt32` ms while the Lua returns `ttl`. Config validation requires `RPM`/`TPM >= 1`, so neither branch is reachable in production.

Redis failures: with `RATELIMIT_FAIL_OPEN=true` (default) the request is allowed and counted as `gateway_ratelimit_decisions_total{decision="fail_open"}`; with `false` the limiter returns `ratelimit.ErrUnavailable` and the handler answers 503.

## 5. Circuit breaker

`internal/breaker` is a consecutive-failure breaker, one instance per provider name, constructed in `cmd/gateway/main.go` with `BREAKER_FAILURE_THRESHOLD` (default 5) and `BREAKER_OPEN_DURATION` (default 30s).

```mermaid
stateDiagram-v2
    [*] --> Closed
    Closed --> Closed: Success() resets failures to 0
    Closed --> Closed: Failure(), failures below threshold
    Closed --> Open: Failure(), failures reach threshold
    Open --> Open: Allow() before openFor elapsed, returns false
    Open --> HalfOpen: Allow() after openFor elapsed, admits one probe
    HalfOpen --> HalfOpen: Allow() while probing, returns false
    HalfOpen --> Closed: Success()
    HalfOpen --> Open: Failure()
```

What counts as a failure is decided by the caller, not the breaker. `router.Route` calls `Failure()` once per provider round that ends in `upstream.ErrUnavailable`, which `upstream.Provider.Do` returns only after all `RETRY_MAX_ATTEMPTS` hit `Retryable` statuses (429, 529, any 5xx) or connection errors. A client-caused 4xx is returned to the client as-is and neither retried nor counted. One exhausted round of three attempts is one failure, so with the default threshold a provider must fail five rounds in a row to open.

The state is exported as `gateway_breaker_state{provider}` with values 0 closed, 1 half-open, 2 open; `breaker.State` constants are ordered to match and must not be reordered.

## 6. Data model

### Postgres (`migrations/0001_init.up.sql`)

```mermaid
erDiagram
    api_keys {
        uuid id PK
        text name
        text key_hash UK "sha256 hex of gw_... plaintext"
        int rpm_limit "default 60"
        int tpm_limit "default 100000"
        timestamptz created_at
        bool disabled
    }
    usage_events {
        bigserial id PK
        timestamptz ts "request start"
        uuid key_id FK
        text provider "anthropic|openai|vllm|none"
        text model
        int input_tokens
        int output_tokens
        bool estimated "true when upstream reported no usage"
        numeric cost_usd "numeric(12,6)"
        int latency_ms
        int status "HTTP status, 499 for client disconnect"
        text request_id
    }
    api_keys ||--o{ usage_events : "key_id"
```

Indexes: `usage_events_key_ts_idx (key_id, ts DESC)` serves `/admin/keys/{id}/usage`; `usage_events_ts_idx (ts)` serves time-range sweeps. The `usage_daily` view groups by key, provider, model and day. Plaintext keys are never stored; `auth.PgStore.Create` returns the plaintext once.

### Redis key namespaces

| Prefix | Type | Written by | TTL | Contents |
|---|---|---|---|---|
| `rl:{key_id}:requests` | hash `tokens`, `last` | `bucket.lua` | 2 min, refreshed per call | request bucket |
| `rl:{key_id}:tokens` | hash `tokens`, `last` | `bucket.lua`, `adjust.lua` | 2 min | token bucket |
| `idem:{key_id}:{Idempotency-Key}` | string (JSON `idempotency.Stored`) | `idempotency.RedisStore` | `IDEMPOTENCY_TTL` (24h) | status, selected headers, body |
| `cache:{uuid}` | hash `model`, `vec`, `resp` | `cache.Cache.Store` | `CACHE_TTL` (1h) | FLOAT32 little-endian vector + response body |
| `cache_idx` | RediSearch index, HNSW, COSINE, `DIM=EMBEDDING_DIM` | `cache.Cache.EnsureIndex` at startup | none | index over `cache:*` |

## 7. Cross-cutting concerns

### Configuration

`config.LoadFrom` reads every variable through one `env` helper that collects parse errors, then `Validate` collects cross-field errors; the process exits with all of them joined. Secrets are redacted in the startup log line (`Config.String`). Only `ADMIN_TOKEN` has no default. `Providers` is a fixed map of three entries (`anthropic`, `openai`, `vllm`); a provider is only constructed in `main.go` when its base URL is non-empty, and `Validate` requires a base URL and (except for vllm) an API key for every provider that appears in `MODEL_ROUTES`. `EMBEDDING_URL=""` disables the cache (`CacheEnabled`).

### Logging

`slog` with a JSON handler on stdout, level from `LOG_LEVEL`. `accessLog` writes one `"request"` line per request with `request_id`, `method`, `path`, `status`, `duration_ms`, `upstream_ms`, `key_id`, `provider`, `model`, `stream`. Every warning or error inside the chain carries `request_id`. Guard decisions log `reason` and `score`; the limiter logs `fail_open`; the meter logs dropped events.

### Error handling

Packages return sentinel errors (`errors.New`) or small error types, wrapped with `%w`; `internal/server` is the only place that turns them into HTTP responses via `writeError`, which emits an envelope both SDKs parse: `{"type":"error","error":{"type":"...","message":"..."}}`.

| Sentinel / condition | Where | Status | `error.type` |
|---|---|---|---|
| no key header, `auth.ErrInvalidKey`, `auth.ErrNotFound` | authenticate | 401 | `authentication_error` |
| `auth.ErrDisabled` | authenticate | 403 | `permission_error` |
| other `Store.KeyByHash` error | authenticate | 503 | `api_error` |
| `http.MaxBytesError` | guardBody | 413 | `invalid_request_error` |
| invalid JSON, missing `model` | guardBody | 400 | `invalid_request_error` |
| `guard.BlockError` (wraps `guard.ErrBlocked`) | guardBody | 400 | `guard_blocked` |
| limiter refused | rateLimit | 429 + `Retry-After` | `rate_limit_error` |
| `ratelimit.ErrUnavailable` (fail-closed) | rateLimit | 503 | `api_error` |
| `router.ErrNoRoute` | routeError | 404 | `not_found_error` |
| `router.ErrAllFailed` | routeError | 502 | `api_error` |
| client context cancelled | routeError | nothing written; metered as 499 | |
| upstream read or translation failure | handleChat | 502 | `api_error` |
| upstream non-2xx (400, 401, 404...) | handleChat | passed through unchanged | provider's own body |
| wrong admin token | adminAuth | 401 | `authentication_error` |

`upstream.ErrUnavailable` never reaches the client directly; the router converts it into a fallback or into `ErrAllFailed`.

### Metrics

All collectors live in `internal/metrics` (the one package allowed global state). Exposed at `GET /metrics`.

| Name | Type | Labels | Set by |
|---|---|---|---|
| `gateway_requests_total` | counter | `route`, `provider`, `status` | server.metrics |
| `gateway_request_duration_seconds` | histogram | `route`, `provider` | server.metrics |
| `gateway_upstream_duration_seconds` | histogram | `provider` | server.metrics (only when upstream > 0) |
| `gateway_overhead_seconds` | histogram | `route` | server.metrics, `max(0, total - upstream)` |
| `gateway_tokens_total` | counter | `key_id`, `provider`, `model`, `direction` (`input`/`output`) | server.finish |
| `gateway_cost_usd_total` | counter | `key_id`, `provider`, `model` | server.finish |
| `gateway_ratelimit_decisions_total` | counter | `decision` (`allowed`, `limited`, `fail_open`, `fail_closed`) | ratelimit.Limiter |
| `gateway_cache_events_total` | counter | `result` (`hit`, `miss`, `store`, `disabled`, `error`) | cache.Cache, server.cached |
| `gateway_breaker_state` | gauge | `provider` (0 closed, 1 half-open, 2 open) | router |
| `gateway_guard_blocks_total` | counter | `reason` (`injection`, `pii_<kind>`, `pii_redacted`) | guard |
| `gateway_stream_active` | gauge | none | stream.Copy |

`route` is the chi route pattern (`/v1/messages`), `provider` is `none` before routing, `cache` for a cache hit, `replay` for an idempotent replay. `key_id` is a label, so cardinality grows with the number of keys; acceptable for a portfolio-scale deployment, something to drop before thousands of keys.

### Graceful shutdown

`main.go` runs three goroutines in an `errgroup`: `meter.Run`, `http.Server.ListenAndServe`, and a waiter. On SIGINT/SIGTERM the waiter calls `httpSrv.Shutdown` with `SHUTDOWN_TIMEOUT` (default 30s), which lets in-flight requests, including open streams, finish. Only after `Shutdown` returns is the meter context cancelled, so every `meter.Record` issued by a handler has been enqueued; `Meter.Run` then drains the channel and flushes with a 5s `flushTimeout`. Startup pings Redis and Postgres with a 15s `startupTimeout` and fails fast.

## 8. Deployment

**Compose (`make dev`)**: builds the gateway image from `infra/docker/Dockerfile` (multi-stage, `CGO_ENABLED=0`, `gcr.io/distroless/static:nonroot`), runs migrations once via `migrate/migrate`, starts both mock upstreams, caps the gateway at 1 vCPU / 256 MB so load numbers are comparable. `PROFILE=--profile observability` adds Prometheus (5s scrape of `gateway:8080`) and Grafana with the provisioned dashboard.

**Container elsewhere**: the image is pushed to `ghcr.io/<repo>` by CI on `main`. Supply the env from `.env.example`, run `migrate ... up` against the database before the first start, and point `ANTHROPIC_BASE_URL` / `OPENAI_BASE_URL` at the real providers (the defaults already do).

**Horizontal scaling**: the service holds no per-request state outside Redis and Postgres. Rate limits, idempotency entries and the semantic cache are shared through Redis, so N replicas behind a load balancer enforce one quota per key. Two things are per replica: the auth key cache (TTL `AUTH_CACHE_TTL`, so a disabled key keeps working on a replica for up to 60s) and the circuit breakers (each replica learns from its own traffic). Readiness is `GET /readyz`, which pings Redis and Postgres with a 2s timeout.

## 9. Decision log

| ADR | Decision | Where it lands in code |
|---|---|---|
| [001](adr/001-go-for-the-gateway.md) | Go, stdlib `net/http` + chi, no framework | `cmd/gateway/main.go`, `internal/server` |
| [002](adr/002-token-bucket-in-redis.md) | Per-key token buckets as one atomic Lua call, estimate up front, reconcile after, fail-open switch | `internal/ratelimit/{bucket.lua,adjust.lua,limiter.go}`, `RATELIMIT_FAIL_OPEN` |
| [003](adr/003-circuit-breaker-per-upstream.md) | Consecutive-failure breaker per provider with a single half-open probe; router skips open breakers | `internal/breaker`, `router.Route`, `gateway_breaker_state` |
| [004](adr/004-sse-passthrough-with-token-counting.md) | Byte-exact SSE passthrough; usage read from the provider's own events; `stream_options.include_usage` injected for OpenAI shape | `internal/stream`, `upstream.Prepare`, `estimated` column |
| [005](adr/005-semantic-cache-redis-vector.md) | Semantic cache in Redis Stack vector search, opt-in via `X-Gateway-Cache: true`, threshold `CACHE_SIMILARITY_THRESHOLD` | `internal/cache`, `server.cached` |
| [006](adr/006-retries-backoff-idempotency.md) | Exponential backoff with full jitter inside one provider; fallback is the router's job; `Idempotency-Key` replays for non-streaming | `upstream.Backoff`, `upstream.Provider.Do`, `internal/idempotency`, `server.idempotent` |

## 10. Limits

Stated plainly, because they shape what you can route:

- **Cross-shape translation is non-streaming and text-only.** `upstream.Translate` and `upstream.TranslateResponse` carry model, messages with string or text parts, system prompt, temperature, top_p, max_tokens and stop sequences. Tools, tool results, images, `response_format`, `n`, `logprobs`, thinking parameters and `metadata` are dropped silently. For a streaming request `router.Route` skips every provider whose shape differs from the client's, so an Anthropic-shaped stream can only fall back to another Anthropic-shaped provider.
- **Breakers are per replica.** No breaker state is shared through Redis; each replica trips and recovers on its own traffic. With few replicas this is fine and saves a hot-path Redis call (ADR-003).
- **The semantic cache needs Redis Stack** (or Redis 8 with the search module) and a RESP2 connection: `main.go` forces `Protocol: 2` because `cache.parseSearch` reads the flat-array `FT.SEARCH` reply. Plain Redis works for everything else; with `EMBEDDING_URL` empty the cache is never constructed.
- **Cache hits and idempotent replays are metered as zero-cost rows** (provider `cache` / `replay`); they still consume one request-per-minute token.
- **Reconcile needs a live client.** `Reconcile` runs on the request context after the handler returns; if the client has already disconnected the call fails and is logged, leaving the estimate charged.
- **Auth cache lag.** Disabling a key takes effect per replica after at most `AUTH_CACHE_TTL`.
- **Guard is heuristic.** PII is regex plus Luhn and digit-count classification; injection scoring is a weighted regex list. It is a pre-filter, not a classifier.
