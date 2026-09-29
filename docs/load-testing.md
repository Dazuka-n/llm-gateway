# Load testing

The k6 scripts in `infra/k6/` measure the gateway, not an LLM: both run against the Python mock upstream from `infra/docker/compose.yml`, which answers after a fixed `LATENCY_MS` (20 ms) with a canned response, streaming or not. Results go in the README table.

## Prerequisites

```bash
make dev                          # foreground: gateway (1 vCPU / 256 MB), redis-stack, postgres, migrate, mock-a, mock-b
export GW_KEY=$(make -s seed-key) # second terminal; POST /admin/keys with rpm 6000, tpm 1000000
```

`seed-key` uses `ADMIN_TOKEN=dev-admin-token` and `GATEWAY_URL=http://localhost:8080` from the Makefile; override both on the make command line if `.env` differs. k6 itself must be installed (`k6 version`).

Optional: `make dev PROFILE=--profile observability` also starts Prometheus and Grafana (`http://localhost:3000`, anonymous admin) with the dashboard in `infra/grafana/dashboards/llm-gateway.json`.

## `make load`

Runs `k6 run --summary-export=k6-load.json infra/k6/load.js`. Two scenarios run in parallel for `DURATION` (default `2m`):

| Scenario | Executor | Default | What it posts |
|---|---|---|---|
| `nonstream` | `constant-arrival-rate`, 100 pre-allocated VUs, max 400 | `RPS=500` | `/v1/messages`, `stream:false`, `max_tokens:64`, one user message |
| `stream` | `constant-vus` | `STREAM_VUS=50` | `/v1/messages`, `stream:true`; checks `Content-Type: text/event-stream` and that the body contains `message_stop` |

Env knobs: `BASE_URL` (default `http://localhost:8080`), `GW_KEY` (required), `RPS`, `DURATION`, `STREAM_VUS`, `MODEL` (default `claude-sonnet-5-5`).

Thresholds (the run fails if any is missed):

| Threshold | Value |
|---|---|
| `http_req_failed` | rate < 1% |
| `gateway_overhead_ms` | p(99) < 15 ms |
| `http_req_duration{scenario:nonstream}` | p(99) < 250 ms |

The CI job `load-smoke` runs the same script at `RPS=200`, `DURATION=30s`, `STREAM_VUS=10` against the compose stack and uploads `k6-smoke.json`.

## `make chaos`

```makefile
MOCK_FAIL_RATE=0.3 docker compose ... up -d --force-recreate mock-upstream
k6 run --summary-export=k6-chaos.json infra/k6/chaos.js
MOCK_FAIL_RATE=0 docker compose ... up -d --force-recreate mock-upstream
```

Only `mock-upstream` (mock-a, what `ANTHROPIC_BASE_URL` points to) is restarted with a 30% chance of answering 529, 503 or 429 per request; `mock-upstream-b` (what `OPENAI_BASE_URL` points to) stays healthy. `chaos.js` posts non-streaming `/v1/messages` at `RPS=100` for `DURATION=1m` and records:

- `fallback_rate`: fraction of 200s whose `X-Gateway-Provider` is not `PRIMARY_PROVIDER` (default `anthropic`).
- `served_by_provider`: counter tagged with the provider header.

Thresholds: `http_req_failed` rate < 1% and `fallback_rate` > 0. A passing run means the retry loop (`RETRY_MAX_ATTEMPTS=3`, `Retryable` on 429/5xx/529) absorbed most failures inside `anthropic` and the router fell back to `openai` for the rest, with cross-shape translation since the request is non-streaming. With the default `BREAKER_FAILURE_THRESHOLD=5` and a 30% independent failure rate, three consecutive failures (one exhausted round) happen in about 2.7% of requests, so the breaker rarely opens at this setting; raise `MOCK_FAIL_RATE` to 0.9 to watch `gateway_breaker_state{provider="anthropic"}` go to 2 and `X-Gateway-Attempts` drop to 1 as the primary is skipped.

Note that the chaos scenario is non-streaming on purpose: a streaming `/v1/messages` request can only fall back to another Anthropic-shaped provider, and compose has none.

## How overhead is computed

The gateway sets `X-Gateway-Upstream-Ms` on every proxied response to the milliseconds between calling `router.Route` and receiving upstream response headers (`internal/server/handlers.go`). k6 computes, per response:

```
gateway_overhead_ms = max(0, http_req_duration - X-Gateway-Upstream-Ms)
```

and records it as a `Trend` so the summary reports p(50/90/95/99). Responses without the header increment `missing_upstream_header` (should be 0; a non-zero value means requests failed before routing, for example 429s).

What the number includes: TLS-free local HTTP parsing, chi routing, auth cache lookup, body read and guard regexes, one Redis `EVALSHA` for the rate limiter, response copy, access log, metrics, plus client-side k6 time. What it excludes: the mock's 20 ms sleep and its network hop, since both are inside the upstream measurement. For streams the header covers time to first byte only, so overhead for the `stream` scenario includes the whole body copy; read the non-stream number as the gateway's per-request cost.

Server-side, the same quantity is `gateway_overhead_seconds{route}` (histogram, `max(0, total - upstream)` in `server.metrics`), which the Grafana panel "Gateway overhead p99 by route" plots. The two should agree within client-side noise.

## Capturing resources

While `make load` runs, in another terminal:

```bash
docker stats --no-stream --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}" llm-gateway-gateway-1
```

Take it around the one-minute mark. CPU is a percentage of the 1 vCPU limit; memory is RSS against the 256 MB limit.

## Results table template

Same columns as the README. Fill one row per scenario.

| Scenario | Sustained RPS | p50 | p95 | p99 | p99 gateway overhead | Errors | CPU / RSS |
|---|---:|---:|---:|---:|---:|---:|---|
| Non-streaming, 500 RPS target | | | | | | | |
| Streaming, 50 concurrent streams | | | | | | | |
| Chaos: provider A at 30% failures | | | | | | fallback rate: | |

Where each cell comes from in `k6-load.json` / `k6-chaos.json` (or the terminal summary):

| Column | Source |
|---|---|
| Sustained RPS | `metrics.http_reqs.rate` for the scenario; for `nonstream` compare with the target, and check `dropped_iterations` is 0 (if not, the gateway could not keep up and the real RPS is lower) |
| p50 / p95 / p99 | `metrics["http_req_duration{scenario:nonstream}"].p(50)`, `.p(95)`, `.p(99)`; for streams use the `{scenario:stream}` series, which is full stream duration |
| p99 gateway overhead | `metrics.gateway_overhead_ms.p(99)` (the load script does not tag overhead per scenario; it is dominated by the non-stream requests) |
| Errors | `metrics.http_req_failed.value` as a percentage; include `checks` pass rate if below 100% |
| CPU / RSS | from `docker stats` above, e.g. `62% / 48 MiB` |
| fallback rate (chaos row) | `metrics.fallback_rate.value`; optionally the split from `served_by_provider` tags |

## Filling the README after a run

1. Run `make load`, then `make chaos`, capturing `docker stats` during the load run.
2. Replace the `_pending first run_` row and the two empty rows in README "Results" with the numbers above. Keep the units: ms for latencies, percentage for errors.
3. State the host once under the table (CPU model, Docker Desktop or native, OS) since the mock's fixed latency makes numbers portable but CPU does not.
4. If the observability profile was up, screenshot the Grafana dashboard with time range "Last 5 minutes" to `docs/img/grafana-load.png` (under 500 KB) as `infra/grafana/README.md` describes; the README references that path.
5. `k6-load.json` and `k6-chaos.json` are gitignored (`k6-*.json`); if you want the raw summaries alongside the README numbers, copy them to `docs/` under a dated name.
6. If a threshold fails, do not edit the threshold to pass; either the setup is wrong (Docker Desktop CPU share, key limits too low causing 429s, `missing_upstream_header` > 0) or the gateway regressed, and the README should say which.
