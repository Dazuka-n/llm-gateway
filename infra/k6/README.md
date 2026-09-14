# Load tests (k6)

Both scripts hit the gateway in front of the Python mock upstream, so the numbers
measure the gateway, not an LLM provider. The mock adds a fixed `LATENCY_MS` (20 ms)
before its first byte; the gateway reports the upstream time in `X-Gateway-Upstream-Ms`
and k6 computes `overhead = http_req_duration - upstream_ms` as the `gateway_overhead_ms` trend.

## Run

```sh
make dev                     # compose up (gateway, redis, postgres, mock upstreams)
export GW_KEY=$(make -s seed-key)
make load                    # 500 RPS non-streaming x 2 min + 50 streaming VUs
make chaos                   # provider A FAIL_RATE=0.3, asserts fallback + error rate < 1%
```

Knobs (env): `BASE_URL`, `RPS`, `DURATION`, `STREAM_VUS`, `MODEL`, `PRIMARY_PROVIDER`.

Capture container resources while the load runs, in a second terminal:

```sh
docker stats --no-stream --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}" llm-gateway-gateway-1
```

Save the k6 summary for the README: `k6 run --summary-export=k6-load.json infra/k6/load.js`.

## Thresholds

| Script   | Threshold                         |
|----------|-----------------------------------|
| load.js  | `http_req_failed` rate < 1%       |
| load.js  | `gateway_overhead_ms` p(99) < 15  |
| load.js  | non-stream `http_req_duration` p(99) < 250 ms |
| chaos.js | `http_req_failed` rate < 1%       |
| chaos.js | `fallback_rate` > 0 (`X-Gateway-Provider` flipped) |

## Results template

Copy into the README after a run on the 1-vCPU / 256 MB container from `compose.yml`.

| Metric                         | Value |
|--------------------------------|-------|
| RPS sustained (non-stream)     |       |
| Streams concurrent             | 50    |
| p50 total latency              |       |
| p95 total latency              |       |
| p99 total latency              |       |
| p99 gateway overhead           |       |
| Error rate                     |       |
| Gateway CPU (docker stats)     |       |
| Gateway RSS (docker stats)     |       |
| Chaos: error rate at FAIL_RATE=0.3 |   |
| Chaos: % served by fallback    |       |
| Host / date                    |       |
