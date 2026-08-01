# Contributing / Code standards (Go)

Same portfolio-wide rules as the Python projects, translated to Go.

## Layout

```
cmd/gateway/          main: wiring only (flags, config, construct, serve)
internal/config/      typed config from env, validated at startup
internal/server/      HTTP handlers, middleware chain, routes
internal/auth/        API-key lookup + hashing
internal/ratelimit/   token bucket in Redis (Lua)
internal/router/      model -> provider routing, fallback ordering
internal/breaker/     per-upstream circuit breaker
internal/upstream/    one Provider type per configured upstream: retry, backoff, translation
internal/idempotency/ Idempotency-Key replay store (Redis)
internal/ids/         request and key id generation
internal/stream/      SSE passthrough + token counting
internal/cache/       semantic cache (embed -> Redis vector search)
internal/meter/       cost metering -> Postgres
internal/guard/       prompt-injection + PII pre-filter
internal/metrics/     Prometheus collectors
migrations/           SQL migrations (golang-migrate)
```

Dependency rule: `cmd → server → {auth, ratelimit, router, cache, meter, guard, idempotency} → {upstream, breaker, stream, metrics, ids}`.
`internal/` packages never import `server`. Interfaces are defined by the **consumer**, not the provider.

## Style (Effective Go)

- `gofmt` + `goimports`; `golangci-lint` in CI (`errcheck`, `govet`, `staticcheck`, `revive`, `gosec`, `errorlint`).
- Exported `PascalCase`, unexported `camelCase`. Short receiver names (`g *Gateway`, `l *Limiter`).
- Interfaces are small and named by capability: `Router`, `Limiter`, `Provider`, `Meter`. No `I` prefix.
- Errors are values. Wrap with context: `fmt.Errorf("routing request: %w", err)`. Sentinel errors as `var ErrRateLimited = errors.New(...)`. Check with `errors.Is` / `errors.As`.
- `context.Context` is the first parameter of anything that does I/O.
- No global state except metrics collectors. Everything else is constructed in `cmd/gateway/main.go` and injected.
- Constants over magic values: `const defaultBurst = 20`.
- Structured logging with `log/slog` (JSON handler), request id in every line.
- Goroutines must have a clear owner and a way to stop (`context` cancellation, `errgroup`).

## Testing

- Table-driven tests, `t.Run` subtests, `t.Parallel()` where safe.
- Unit tests next to the code (`*_test.go`), no network.
- Integration tests in `test/integration` use `testcontainers-go` for Redis + Postgres and `httptest` fake upstreams; build tag `integration`.
- Load test with k6 (`infra/k6/`), results in the README.
- `go test -race ./...` in CI.

## Git

Conventional Commits: `feat(ratelimit): lua token bucket`, `fix(stream): flush on every event`. Feature branches + PRs.

## Make targets

`make dev` · `make test` · `make test-integration` · `make lint` · `make fmt` · `make load` · `make build`
