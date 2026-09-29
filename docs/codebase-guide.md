# Codebase guide

How to read `llm-gateway` in one sitting. Every package under `internal/` is small enough to read top to bottom; this guide gives the order, the map, and the things that bite.

## Reading order

Read leaves first so each package you open only depends on things you have already seen.

```mermaid
flowchart LR
    config --> metrics --> breaker --> upstream --> stream --> ratelimit --> auth --> idempotency --> cache --> meter --> router --> server --> cmd
```

1. `internal/config` - every knob, its env name and default. Nothing else makes sense without it.
2. `internal/metrics` - the vocabulary (metric names, label constants) every other package writes into.
3. `internal/breaker` - 120 lines, self-contained state machine.
4. `internal/upstream` - one provider client: shapes, retry maths, body translation.
5. `internal/stream` - SSE frame copier and the two usage parsers.
6. `internal/ratelimit` - Go bucket maths, the two Lua scripts, the Limiter wrapper.
7. `internal/auth` - key format, hashing, TTL+LRU cache, Postgres store.
8. `internal/idempotency` - stored response envelope and Redis store.
9. `internal/cache` - embedder, HNSW index, KNN lookup.
10. `internal/meter` - buffered batch writer to `usage_events`, prices.
11. `internal/router` - ordered fallback over providers and breakers.
12. `internal/server` - the middleware chain, handlers, admin, response helpers.
13. `cmd/gateway` - wiring only.

`internal/guard` and `internal/ids` are leaves you can read any time; guard is only used by server.

## Dependency rule

```
cmd -> server -> {auth, guard, ratelimit, idempotency, cache, meter, router} -> {upstream, breaker, stream, metrics, ids}
```

- `internal/*` never imports `server`. `server` defines the interfaces it consumes (`Authenticator`, `Limiter`, `Guard`, `Idempotency`, `Cache`, `Router`, `Meter`, `KeyAdmin`, `UsageReader`); the concrete types in other packages satisfy them without knowing it.
- Interfaces belong to the consumer: `router.Provider` and `router.Breaker` live in `router`, `auth.Store` in `auth`, `meter.Sink` in `meter`, `cache.Embedder` in `cache`, `stream.UsageParser` in `stream`, `idempotency.Store` in `idempotency`.
- `metrics` is the only package with global state (promauto collectors). Everything else is constructed in `main.go` and injected through `server.Deps`.
- `config` imports nothing internal and is imported only by `cmd`; packages take plain values (durations, ints), never `*config.Config`.

## Module map

| File | What it holds | Key identifiers |
|---|---|---|
| `cmd/gateway/main.go` | Load config, open Redis (RESP2) and Postgres, build providers/breakers/router/guard/meter/server, run errgroup, drain on SIGTERM | `run`, `newLogger`, `readHeaderTimeout`, `startupTimeout` |
| `internal/config/config.go` | Env parsing with collected errors, defaults, `Validate`, secret-redacting `String` | `Config`, `Provider`, `LoadFrom`, `CacheEnabled`, `ProviderAnthropic/OpenAI/VLLM` |
| `internal/metrics/metrics.go` | All Prometheus collectors and shared label constants | `Requests`, `RequestDuration`, `UpstreamDuration`, `Overhead`, `Tokens`, `Cost`, `RateLimitDecisions`, `CacheEvents`, `BreakerState`, `GuardBlocks`, `StreamActive`, `Handler` |
| `internal/breaker/breaker.go` | Mutex-guarded consecutive-failure breaker with single probe | `Breaker`, `State` (`Closed`, `HalfOpen`, `Open`), `Allow`, `Success`, `Failure`, `NewWithClock` |
| `internal/upstream/provider.go` | `Provider` client: build request per shape, retry loop, `ErrUnavailable` | `Shape`, `Request`, `Config`, `Provider.Do`, `Prepare`, `ErrUnavailable` |
| `internal/upstream/retry.go` | Retryable statuses and full-jitter backoff | `RetryPolicy`, `Retryable`, `Backoff`, `StatusOverloaded` |
| `internal/upstream/translate.go` | OpenAI <-> Anthropic request and response translation, usage injection | `Translate`, `TranslateResponse`, `InjectIncludeUsage`, `ContentText`, `defaultMaxTokens` |
| `internal/stream/stream.go` | Frame-by-frame SSE copy with flush and side-channel parsing | `UsageParser`, `Copy`, `dataPayload` |
| `internal/stream/anthropic.go` | Usage from `message_start` / `message_delta` | `AnthropicParser`, `ParseBody` |
| `internal/stream/openai.go` | Usage from the final chunk with `usage` | `OpenAIParser`, `ParseBody` |
| `internal/ratelimit/bucket.go` | Pure Go mirror of the Lua maths, unit-tested | `bucket`, `refill`, `take`, `perMinuteRate` |
| `internal/ratelimit/bucket.lua` | Atomic refill-and-take across two hashes | KEYS `rl:{id}:requests`, `rl:{id}:tokens`; returns `{allowed, retry_after_ms, which}` |
| `internal/ratelimit/adjust.lua` | Post-response reconcile, may leave debt | `tokens = min(burst, tokens + delta)` |
| `internal/ratelimit/limiter.go` | `redis.Script` wrappers, fail-open, estimate | `Limiter`, `Limits`, `Decision`, `Allow`, `Reconcile`, `EstimateTokens`, `ErrUnavailable` |
| `internal/auth/auth.go` | Key prefix, sha256, header extraction, TTL+LRU `Authenticator` | `KeyPrefix`, `Hash`, `Generate`, `FromRequest`, `Authenticate`, `ErrInvalidKey/NotFound/Disabled` |
| `internal/auth/pg.go` | `api_keys` reads and inserts | `PgStore.KeyByHash`, `PgStore.Create` |
| `internal/idempotency/idempotency.go` | Stored envelope, size cap, Redis store | `Header`, `ReplayHeader`, `Stored`, `Handler.Lookup/Save`, `RedisStore` |
| `internal/cache/cache.go` | HNSW index, KNN lookup, HTTP embedder, RESP2 reply parser | `IndexName`, `Header`, `Cache.EnsureIndex/Lookup/Store`, `HTTPEmbedder`, `parseSearch`, `escapeTag` |
| `internal/meter/meter.go` | Non-blocking `Record`, batch `Run` loop, shutdown drain | `Event`, `Sink`, `Meter.Record`, `Meter.Run` |
| `internal/meter/pg.go` | Batched insert, per-key usage aggregate | `PgSink.WriteBatch`, `PgSink.UsageByModel`, `ModelUsage` |
| `internal/meter/prices.go` | USD per million tokens, defaults plus `PRICES_JSON` merge | `Prices`, `DefaultPrices`, `ParsePrices`, `Cost` |
| `internal/router/router.go` | Ordered fallback, breaker gating, shape gating for streams | `Provider`, `Breaker`, `Result`, `Route`, `Candidates`, `DefaultRoute`, `ErrNoRoute`, `ErrAllFailed` |
| `internal/guard/guard.go` | PII regexes with Luhn/digit-count classifier, injection score, body rewrite | `Guard.Check`, `InjectionScore`, `FindPII`, `Redact`, `Luhn`, `BlockError`, `ErrBlocked` |
| `internal/ids/ids.go` | crypto/rand UUIDv4 and hex without a dependency | `UUID`, `Hex` |
| `internal/server/server.go` | Consumer interfaces, `Deps`, `Options`, route table, health | `New`, `Handler`, `readyz`, `Header*` constants |
| `internal/server/state.go` | Per-request `state`, `statusWriter`, body `recorder` | `state`, `reqInfo`, `withState`, `stateFrom`, `newRecorder` |
| `internal/server/middleware.go` | The eight middlewares in chain order | `requestID`, `accessLog`, `metrics`, `authenticate`, `guardBody`, `rateLimit`, `idempotent`, `cached`, `parseInfo` |
| `internal/server/handlers.go` | Proxy handler, error mapping, metering | `handleChat`, `routeError`, `finish`, `upstreamHeaders`, `parserFor` |
| `internal/server/admin.go` | Admin token check, key creation, usage report | `adminAuth`, `createKey`, `keyUsage` |
| `internal/server/respond.go` | Error envelope both SDKs parse | `writeJSON`, `writeError`, `errorBody` |
| `test/integration/gateway_test.go` | testcontainers Redis Stack + Postgres, httptest fakes, end-to-end assertions (build tag `integration`) | `setup`, `fakeUpstream`, `TestGateway` |

## Deep dives

### config

- **Purpose:** turn environment variables into one validated `Config` so the process fails at startup, not on the first request.
- **Why it exists separately:** every other package takes plain values; keeping env parsing in one place means no `os.Getenv` anywhere else and one list of defaults.
- **Inputs-outputs:** `LoadFrom(lookup)` takes an `os.LookupEnv`-shaped function (tests pass a map) and returns `*Config` or a joined list of every parse and validation error.
- **Collaborators:** only `cmd/gateway`. `String()` is what the startup log prints, with `ADMIN_TOKEN`, provider keys and URL passwords redacted.
- **Extension points:** add a field, an `e.str/int/dur` line, a `Validate` rule and a line in `.env.example`. New providers go in the fixed `Providers` map plus a `Provider*` constant.
- **Gotchas:** an empty env value is treated as unset (falls back to the default). `Validate` only checks providers that appear in `MODEL_ROUTES`, so an unrouted provider with a bad URL is silently ignored. The built-in `MODEL_ROUTES` default routes `claude-sonnet-5-5`, while `.env.example`, `scripts/demo.sh` and k6 use `claude-sonnet-5-5`; only `.env.example`'s `PRICES_JSON` prices the latter.

### metrics

- **Purpose:** declare every Prometheus collector once with `promauto`, plus the label value constants (`DecisionAllowed`, `CacheHit`, `DirectionInput`...) so dashboards see one vocabulary.
- **Why it exists separately:** it is the single sanctioned piece of global state; isolating it keeps the other packages constructor-injected and makes `Handler()` the only thing `server` needs to mount.
- **Inputs-outputs:** none at runtime; packages call `metrics.X.WithLabelValues(...).Inc/Observe/Set`. `Handler()` returns `promhttp.Handler()`.
- **Collaborators:** server (requests, latency, tokens, cost), ratelimit (decisions), cache and server (cache events), router (breaker gauge), guard (blocks), stream (active streams).
- **Extension points:** add a collector here and a panel in `infra/grafana/dashboards/llm-gateway.json`.
- **Gotchas:** `gateway_tokens_total` and `gateway_cost_usd_total` carry `key_id`, so series count grows per API key. `gateway_breaker_state` is set from `breaker.State` integer values, which is why the `State` constants must not be reordered.

### breaker

- **Purpose:** per-provider circuit breaker: trip after N consecutive failures, stay open for a cooldown, admit exactly one probe, close on its success.
- **Why it exists separately:** it has no knowledge of HTTP; the caller decides what a failure is. That keeps it testable with a fake clock (`NewWithClock`) and reusable for any dependency.
- **Inputs-outputs:** `Allow() bool` (may transition Open to HalfOpen), `Success()`, `Failure()`, `State()`.
- **Collaborators:** `router.Route` calls `Allow` before each provider and `Success`/`Failure` after; `router` mirrors the state into `gateway_breaker_state`.
- **Extension points:** a failure-ratio window instead of consecutive count would live entirely inside `Failure`/`Success`; the interface in `router` would not change.
- **Gotchas:** `Failure()` in the Open state is a no-op and `Success()` from any state closes. While a probe is in flight every other `Allow()` returns false, so a slow probe blocks that provider for the probe's duration. The router counts one failure per exhausted retry round, not per HTTP attempt, so the effective trip point is `BREAKER_FAILURE_THRESHOLD * RETRY_MAX_ATTEMPTS` bad responses.

### upstream

- **Purpose:** one `Provider` type that talks to any of the three providers: builds the request for its shape, retries retryable failures with full-jitter backoff, and translates bodies when client and provider shapes differ.
- **Why it exists separately:** retry policy and wire-shape knowledge are provider concerns; the router should only see "did this provider ultimately answer".
- **Inputs-outputs:** `Do(ctx, Request{Shape, Model, Body, Stream})` returns `(*http.Response, attempts, error)`; non-retryable responses (2xx and client 4xx) come back unchanged, exhaustion returns an error wrapping `ErrUnavailable`.
- **Collaborators:** `router` (caller), `stream`/`server` consume the response. `Prepare` calls `Translate` and `InjectIncludeUsage`.
- **Extension points:** a new OpenAI-compatible provider needs no code, only config (vllm is exactly that). A new wire shape needs a `Shape` constant, `Path()`, headers in `send`, and both translation directions.
- **Gotchas:** `Backoff(attempt)` is uniform in `[0, min(max, base*2^attempt))`, so a retry can sleep 0 ms. Retried bodies are drained up to 64 KiB (`drainLimit`) to reuse connections. Translation is text-only: tools, images, `response_format`, `n`, `logprobs` and thinking fields are dropped without error. `max_tokens` defaults to 1024 when going to Anthropic. The `http.Client` must use `ResponseHeaderTimeout`, never `Timeout`, or streams die at `UPSTREAM_TIMEOUT`.

### stream

- **Purpose:** copy SSE from the upstream body to the client one frame at a time, flushing after each, while feeding every frame to a `UsageParser` that extracts token counts (ADR-004).
- **Why it exists separately:** the passthrough loop and the two provider event grammars are the only code that must understand SSE; keeping it out of `server` keeps the handler short and lets `testdata/*.txt` drive table tests.
- **Inputs-outputs:** `Copy(ctx, w, r, parser)` returns bytes written; parsers expose `Usage() (input, output, ok)` where `ok` means a final output count arrived.
- **Collaborators:** `server.handleChat` picks the parser by provider shape (`parserFor`) and reads `Usage()` after `Copy`; `metrics.StreamActive` is bumped inside `Copy`.
- **Extension points:** a new provider shape is one more `UsageParser` with `Feed` and `ParseBody`.
- **Gotchas:** frames are split on a blank line, and a trailing frame without a blank line is still emitted on EOF. `AnthropicParser` only sets `ok` on `message_delta`, so a stream cut before that is recorded as `estimated=true`. `OpenAIParser` relies on the gateway having injected `stream_options.include_usage`; an upstream that ignores it yields `ok=false`. The client's context cancels the upstream read on disconnect; `Copy` returns `stream cancelled` and the handler logs at Warn.

### ratelimit

- **Purpose:** charge a key's request bucket and token bucket in one atomic Redis call, then reconcile the token bucket once real usage is known (ADR-002).
- **Why it exists separately:** the maths (`bucket.go`) is pure and unit-tested; the Lua is the production copy; `limiter.go` owns the Redis plumbing and the fail-open policy.
- **Inputs-outputs:** `Allow(ctx, keyID, Limits{RPM,TPM}, estTokens)` returns `Decision{Allowed, RetryAfter, Limit}`; `Reconcile(ctx, keyID, lim, estimated, actual)` adjusts by `estimated - actual`. `EstimateTokens(body)` is `max(1, len/4)`.
- **Collaborators:** `server.rateLimit` calls both; Redis via `redis.Scripter` (`redis.Script.Run` does EVALSHA with EVAL fallback).
- **Extension points:** a different cost model (per-model weights, output-only charging) changes only the `estTokens` and `actual` the middleware passes.
- **Gotchas:** burst equals the per-minute limit, so a fresh key can spend a whole minute's budget instantly. `adjust.lua` lets the bucket go negative (debt) and returns 0 without writing when the hash has expired, so a late reconcile on an idle key is lost. The two Lua scripts and `bucket.go` are maintained by hand in parallel; a change to one must be mirrored in the other and in both test suites. When `rate <= 0`, Go returns `MaxInt32` ms and Lua returns `ttl` ms; unreachable because config requires limits `>= 1`.

### auth

- **Purpose:** resolve a `gw_...` plaintext key to an `api_keys` row by sha256 hash, with a TTL+LRU cache so Postgres is not on every request.
- **Why it exists separately:** key format, hashing and the cache are reusable by the admin endpoint (`Generate`, `Hash`) and have no HTTP dependency beyond `FromRequest`.
- **Inputs-outputs:** `FromRequest(r)` reads `Authorization: Bearer` first, then `x-api-key`; `Authenticate(ctx, plaintext)` returns `Key{ID, Name, RPMLimit, TPMLimit, Disabled}` or one of `ErrInvalidKey`, `ErrNotFound`, `ErrDisabled`.
- **Collaborators:** `server.authenticate` maps the sentinels to 401/403/503; `PgStore` implements `Store` and `server.KeyAdmin`.
- **Extension points:** a different backing store implements the one-method `Store`. Per-key scopes would be new columns on `Key`.
- **Gotchas:** an `Authorization` header that is not `Bearer` is a hard miss even if `x-api-key` is present. The cache stores disabled keys too, so disabling takes up to `AUTH_CACHE_TTL` to apply per replica. Keys are hashed with plain sha256 (no salt): fine for 256-bit random keys, wrong for human-chosen secrets.

### idempotency

- **Purpose:** store a finished non-streaming response under `idem:{key_id}:{Idempotency-Key}` and replay it on a repeat (ADR-006).
- **Why it exists separately:** the envelope (`Stored{Status, Headers, Body}`) and the size cap are policy; the middleware in `server` only decides when to call it.
- **Inputs-outputs:** `Lookup` returns `(*Stored, found, err)`; `Save` silently skips bodies over `IDEMPOTENCY_MAX_BODY_BYTES` (default 1 MiB).
- **Collaborators:** `server.idempotent` (recorder tee, header selection), `RedisStore` on `redis.Cmdable`.
- **Extension points:** storing a fingerprint of the request body to reject key reuse with a different payload would be one more field in `Stored`.
- **Gotchas:** the key is scoped per API key, not global, so two tenants can reuse the same string. Streaming requests ignore the header with a Warn log. Only 2xx responses are stored; an error can be retried with the same key. Lookup failures are logged and treated as a miss, so a Redis blip can cause a duplicate upstream call.

### cache

- **Purpose:** semantic response cache: embed the last user message, `FT.SEARCH` the `cache_idx` HNSW index with `KNN 1` filtered by `@model`, return the stored body when `1 - distance >= CACHE_SIMILARITY_THRESHOLD` (ADR-005).
- **Why it exists separately:** it is optional (only built when `EMBEDDING_URL` is set) and the only code that speaks RediSearch.
- **Inputs-outputs:** `Lookup(ctx, model, prompt) ([]byte, hit, err)`, `Store(ctx, model, prompt, resp)`, `EnsureIndex(ctx)` at startup. `HTTPEmbedder` posts `{input, model}` to an OpenAI-compatible `/v1/embeddings` URL with a 5s timeout.
- **Collaborators:** `server.cached` gates on the `X-Gateway-Cache: true` header and non-streaming; `metrics.CacheEvents`.
- **Extension points:** a local embedder implements the one-method `Embedder`. Per-key isolation would add a `key_id` TAG to the schema and the query.
- **Gotchas:** the Redis client must be RESP2 (`ropt.Protocol = 2` in `main.go`); on RESP3 `FT.SEARCH` returns a map and `parseSearch` sees a miss forever. `EMBEDDING_DIM` must match the embedder's output or `HSET` succeeds but the index rejects the vector. The index is created with the dimension at first startup; changing `EMBEDDING_DIM` later requires `FT.DROPINDEX`. Model names are TAG-escaped (`escapeTag`) because `-` is query syntax. Cache hits are metered as zero-cost `cache` rows; temperature is deliberately not inspected (the header is the opt-in).

### meter

- **Purpose:** record one `usage_events` row per request without blocking the request path: `Record` pushes onto a buffered channel, `Run` batches to Postgres every `METER_FLUSH_INTERVAL` or `METER_BATCH_SIZE`.
- **Why it exists separately:** billing writes must never add latency or fail a request; the buffer and drain logic is the only place that trades durability for latency and it should be visible.
- **Inputs-outputs:** `Record(Event)`; `Run(ctx)` returns after draining on cancel. `Prices.Cost(model, in, out)` computes USD from per-million prices, unknown models cost 0.
- **Collaborators:** `server.finish` builds the `Event`; `PgSink` implements `Sink` and `server.UsageReader`; `main.go` owns the `Run` goroutine and cancels it only after `http.Server.Shutdown` returns.
- **Extension points:** a second `Sink` (Kafka, stdout) is one type; `DefaultPrices` is overridden per model by `PRICES_JSON`.
- **Gotchas:** when the channel (`METER_BUFFER`, default 10000) is full, `Record` drops the event and logs at Error; a long Postgres outage under load loses billing rows rather than slowing traffic. A failed batch is logged and discarded, not retried. The final flush has a fixed 5s budget. `cost_usd` is sent as a formatted string to keep `numeric(12,6)` exact.

### router

- **Purpose:** map a model to its ordered provider list (`MODEL_ROUTES`, with `*` as `DefaultRoute`) and try them in order, skipping open breakers, until one answers (ADR-003). It never retries; that is the provider's job (ADR-006).
- **Why it exists separately:** fallback policy and retry policy were unreadable in one loop (see README "what failed"); splitting them keeps each under a screen.
- **Inputs-outputs:** `Route(ctx, upstream.Request)` returns `Result{Resp, Provider, Shape, Attempts}` or `ErrNoRoute` / `ErrAllFailed` wrapping the per-provider errors.
- **Collaborators:** `upstream.Provider` and `breaker.Breaker` via consumer-defined interfaces; `metrics.BreakerState`.
- **Extension points:** weighted or latency-aware ordering changes only `Candidates`. Shared breaker state would be a `Breaker` implementation backed by Redis.
- **Gotchas:** streaming requests skip providers whose shape differs from the client's, so with `.env.example` routes a streaming `/v1/messages` call has one candidate. Only `upstream.ErrUnavailable` counts as a breaker failure; a 4xx is returned as-is and does not trip anything. `Attempts` in the result sums attempts across providers, which is what `X-Gateway-Attempts` reports. A cancelled client context aborts the loop immediately with no breaker update.

### server

- **Purpose:** the HTTP front end: route table, eight middlewares in a fixed order, the proxy handler, admin endpoints, health checks, and the only place that maps errors to status codes.
- **Why it exists separately:** everything else is HTTP-agnostic; concentrating header names, status mapping and the per-request `state` here keeps the other packages free of `net/http` details.
- **Inputs-outputs:** `New(Deps, Options).Handler()`; per-request `state` is created by `requestID` and read via `stateFrom(ctx)` by every later middleware and handler.
- **Collaborators:** everything in `Deps`; `Idempotency` and `Cache` may be nil, which disables those middlewares.
- **Extension points:** a new middleware is one method and one entry in the `g.Use(...)` list in `server.go`; a new proxied endpoint is `handleChat(shape)` plus a parser in `parserFor`.
- **Gotchas:** `guardBody` reads the whole body once (`MAX_BODY_BYTES`) and later stages use `st.body`, so the body may differ from what the client sent after PII redaction. `rateLimit` reconciles on `r.Context()` after the handler returns; if the client has gone, the reconcile fails and is only logged. `idempotent` and `cached` short-circuit but still call `finish()` with zero usage, so hits produce a zero-cost `usage_events` row and refund the token estimate. The `recorder` stops buffering once `MAX_BODY_BYTES` is exceeded and the response is then not stored or cached. `X-Gateway-Upstream-Ms` on a stream measures time to first byte. A client disconnect before any write leaves `statusWriter.status` at 0, which becomes the `status="0"` label.

### cmd/gateway

- **Purpose:** wiring only: load config, build the logger, open Redis and Postgres, construct every dependency, start the errgroup, shut down in the right order.
- **Why it exists separately:** `main` is the one place allowed to know every package; tests construct the same graph by hand in `test/integration/gateway_test.go`, which doubles as a readable example of the wiring.
- **Inputs-outputs:** environment in, exit code out. `run()` returns an error so `main` stays a two-liner.
- **Collaborators:** every package. The `http.Transport` it builds (`ResponseHeaderTimeout = UPSTREAM_TIMEOUT`, `MaxIdleConnsPerHost = 256`, HTTP/2) is shared by all providers.
- **Extension points:** a provider with a non-empty base URL is automatically constructed with its own breaker; readiness probes are entries in `Deps.Ready`.
- **Gotchas:** shutdown order is load-bearing: `httpSrv.Shutdown` first (drains streams up to `SHUTDOWN_TIMEOUT`), then `stopMeter()` so the last `Record` calls are flushed. Redis is forced to `Protocol: 2` for the cache; do not "upgrade" it. Startup fails if Redis or Postgres do not answer within 15s or if `EnsureIndex` fails against a Redis without the search module while `EMBEDDING_URL` is set.

### guard

- **Purpose:** pre-filter request text for PII (email, Indian PAN, phone, Aadhaar, Luhn-valid card numbers) and prompt-injection phrases before the request costs quota or reaches a provider.
- **Why it exists separately:** regex tables and the redact/block policy change independently of the HTTP layer and are unit-tested on strings.
- **Inputs-outputs:** `Check(body)` returns the body to forward (re-encoded JSON only when a redaction happened), a `Result{Redactions, InjectionScore}`, and a `*BlockError{Reason}` wrapping `ErrBlocked` when blocking.
- **Collaborators:** `server.guardBody` maps `BlockError` to 400 `guard_blocked`; `metrics.GuardBlocks`.
- **Extension points:** add a `pattern` or an `injectionSignals` row; a model-based classifier would replace `InjectionScore` behind the same signature.
- **Gotchas:** all digit-based kinds share one number regex and are told apart by digit count, so a 10-digit order number is a "phone". Injection scoring runs before PII and on the joined text of all messages plus the Anthropic `system` field. Re-encoding through `map[string]any` reorders JSON keys and may change number formatting in the forwarded body. Default threshold in code is `0.7`; `.env.example` sets `0.8`.

## Tooling gotchas

- **`-race` needs cgo.** `make test` runs `go test -race ./...`; the race detector requires a C toolchain. On Windows without gcc it fails with `-race requires cgo`; run `go test ./...` locally or install mingw-w64. CI on `ubuntu-latest` is fine.
- **Dependency versions are pinned for Go 1.23.** `go.mod` says `go 1.23` and pins `testcontainers-go v0.34.0`, `go-redis v9.7.0`, `pgx v5.7.1`, `chi v5.1.0`, `client_golang v1.20.5`. Newer testcontainers releases require Go 1.24+; `go get -u` will bump the toolchain requirement and break the Dockerfile's `golang:1.23-alpine` stage.
- **Integration tests need Docker.** `make test-integration` (build tag `integration`) pulls `redis/redis-stack-server:latest` and `postgres:16-alpine` via testcontainers; compose pins `redis-stack-server:7.4.0-v1`.
- **RESP2 is required for `FT.SEARCH`.** See cache above; the integration test sets `Protocol = 2` for the same reason.
- **Streaming never crosses shapes.** A `/v1/messages` stream cannot fall back to `openai` or `vllm`; only non-streaming requests use `Translate`.
- **golangci-lint v2 config.** `.golangci.yml` is `version: "2"` and CI runs `golangci-lint-action@v8` with `v2.1`; a v1 binary will reject the file.
