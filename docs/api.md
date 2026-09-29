# API

The gateway exposes two proxied LLM endpoints, two admin endpoints and three operational endpoints. All bodies are JSON. Header and status behaviour below is taken from `internal/server`.

## Proxied endpoints

| Method | Path | Client shape | Forwarded to |
|---|---|---|---|
| `POST` | `/v1/chat/completions` | OpenAI Chat Completions | provider at `BaseURL + /v1/chat/completions` (openai, vllm) or translated to `/v1/messages` (anthropic) |
| `POST` | `/v1/messages` | Anthropic Messages | provider at `BaseURL + /v1/messages` (anthropic) or translated to `/v1/chat/completions` (openai, vllm) |

The body is the provider's native request. The gateway reads `model`, `stream` and the last `user` message, runs the guard, and forwards the (possibly redacted) body. `model` decides the provider via `MODEL_ROUTES`; a model not listed falls back to the `"*"` route if one exists, else 404.

Translation between shapes happens only for non-streaming requests and only carries text (see [architecture.md, Limits](architecture.md#10-limits)). Streaming requests are served only by providers that speak the client's shape.

### Request headers

| Header | Required | Meaning |
|---|---|---|
| `Authorization: Bearer gw_...` | one of the two | Gateway API key. Checked first; a non-Bearer `Authorization` value is rejected even if `x-api-key` is present. |
| `x-api-key: gw_...` | one of the two | Same key, Anthropic SDK style. |
| `Content-Type: application/json` | yes | |
| `Idempotency-Key: <string>` | no | Non-streaming only. First response with 2xx is stored for `IDEMPOTENCY_TTL` (24h) under `(key, Idempotency-Key)` and replayed on repeat. Ignored with a warning log on streaming requests. |
| `X-Gateway-Cache: true` | no | Opt into the semantic cache for this request. Non-streaming only; no effect when `EMBEDDING_URL` is unset. |
| `X-Request-ID: <string>` | no | Honoured if present, otherwise a UUID is minted. Echoed back and used in every log line. |

Body size is capped at `MAX_BODY_BYTES` (4 MiB); larger bodies get 413.

### Response headers

| Header | When | Value |
|---|---|---|
| `X-Request-ID` | always | the request id |
| `X-Gateway-Provider` | after routing | provider name that answered (`anthropic`, `openai`, `vllm`); `cache` on a cache hit; copied from the stored response on a replay |
| `X-Gateway-Attempts` | after routing | total HTTP attempts across all providers tried (retries plus fallbacks) |
| `X-Gateway-Upstream-Ms` | after routing | milliseconds until upstream headers arrived (time to first byte for streams); `0` on a cache hit |
| `X-Gateway-Idempotent-Replay: true` | replay | response came from the idempotency store |
| `X-Gateway-Cache: hit` or `miss` | request sent `X-Gateway-Cache: true` | cache outcome |
| `Retry-After: <seconds>` | 429 | integer seconds until the exhausted bucket has enough tokens, rounded up, minimum 1 |
| `Content-Type` | always | provider's, or `application/json` after translation / for errors; `text/event-stream` for streams |
| `anthropic-ratelimit-requests-remaining`, `x-ratelimit-remaining-requests` | if the provider sent them | copied through |
| `Cache-Control: no-cache`, `X-Accel-Buffering: no` | streams | prevents proxy buffering |

### Error shape

Every gateway-generated error is a superset of the OpenAI and Anthropic envelopes:

```json
{"type":"error","error":{"type":"rate_limit_error","message":"tokens per minute limit exceeded"}}
```

Errors from the provider (400, 401, 404 and other client-caused 4xx) are passed through unchanged with the provider's own body and status.

| Status | `error.type` | Cause |
|---|---|---|
| 400 | `invalid_request_error` | body is not JSON, `model` missing, body unreadable |
| 400 | `guard_blocked` | guard blocked the request; message is `request blocked: prompt_injection` or `request blocked: pii_<kind>` (`pii_email`, `pii_pan`, `pii_phone`, `pii_aadhaar`, `pii_credit_card`) |
| 401 | `authentication_error` | missing key, wrong prefix, unknown key |
| 403 | `permission_error` | key is disabled |
| 404 | `not_found_error` | no route for the model |
| 413 | `invalid_request_error` | body over `MAX_BODY_BYTES` |
| 429 | `rate_limit_error` | `requests per minute limit exceeded` or `tokens per minute limit exceeded`, with `Retry-After` |
| 502 | `api_error` | all providers failed (retries exhausted, breakers open, or both); upstream body unreadable; translation failed |
| 503 | `api_error` | auth backend unreachable, or rate limiter unreachable with `RATELIMIT_FAIL_OPEN=false` |

With `GUARD_PII_MODE=redact` (default) PII is rewritten to `[REDACTED_EMAIL]`, `[REDACTED_PHONE]` and so on and the request proceeds; `block` returns 400 instead; `off` skips the check. Injection blocking is controlled by `GUARD_INJECTION_MODE` (`block` or `off`) and `GUARD_INJECTION_THRESHOLD`.

### curl examples

Create a key first (see admin below) and export it as `GW_KEY`.

Non-streaming, Anthropic shape:

```bash
curl -sS -D - http://localhost:8080/v1/messages \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-sonnet-5-5","max_tokens":64,"messages":[{"role":"user","content":"Say hi"}]}'
```

Streaming (`-N` disables curl buffering; `-D -` prints the gateway headers before the SSE frames):

```bash
curl -sS -N -D - http://localhost:8080/v1/messages \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"claude-sonnet-5-5","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Say hi"}]}'
```

Expected head of the response:

```
HTTP/1.1 200 OK
Content-Type: text/event-stream
X-Gateway-Attempts: 1
X-Gateway-Provider: anthropic
X-Gateway-Upstream-Ms: 23
X-Request-ID: 7b1f...
Cache-Control: no-cache

event: message_start
data: {"type":"message_start", ...}
```

OpenAI shape with idempotency (run twice; the second prints `X-Gateway-Idempotent-Replay: true` and does not reach the provider):

```bash
curl -sS -o /dev/null -D - http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GW_KEY" \
  -H "Idempotency-Key: order-42" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"Say hi"}]}'
```

Semantic cache opt-in (requires `EMBEDDING_URL`; the second, paraphrased call returns `X-Gateway-Cache: hit`):

```bash
curl -sS -D - http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GW_KEY" \
  -H "X-Gateway-Cache: true" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"What is the refund policy?"}]}'
```

Rate limited (key created with `rpm_limit: 1`, second call):

```
HTTP/1.1 429 Too Many Requests
Retry-After: 60
Content-Type: application/json

{"type":"error","error":{"type":"rate_limit_error","message":"requests per minute limit exceeded"}}
```

## Admin endpoints

Protected by `Authorization: Bearer <ADMIN_TOKEN>` (constant-time compare). Wrong or missing token:

```json
{"type":"error","error":{"type":"authentication_error","message":"invalid admin token"}}
```

### `POST /admin/keys`

Creates a key. The plaintext is returned once; only its sha256 is stored in `api_keys`. `rpm_limit`/`tpm_limit` of 0 or missing fall back to `RATELIMIT_DEFAULT_RPM` (60) and `RATELIMIT_DEFAULT_TPM` (100000).

```bash
curl -sS -X POST http://localhost:8080/admin/keys \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name":"rag-service","rpm_limit":600,"tpm_limit":1000000}'
```

```json
{
  "id": "6f1c2a4e-9b1d-4f0a-8c3e-2d7b5a9e1f00",
  "name": "rag-service",
  "key": "gw_3f9a...64 hex chars...",
  "rpm_limit": 600,
  "tpm_limit": 1000000
}
```

Status 201. Errors: 400 `invalid_request_error` (`invalid JSON body`, `name is required`), 500 `api_error` on insert failure. `scripts/create_key.sh [name] [rpm] [tpm]` wraps this call; `make -s seed-key` prints only the key.

### `GET /admin/keys/{id}/usage?from=<RFC3339>&to=<RFC3339>`

Cost per provider and model for a key over `[from, to)`. Both params optional; default window is the last 24 hours. Aggregates `usage_events`, so rows appear after the meter flush (`METER_FLUSH_INTERVAL`, 500 ms).

```bash
curl -sS "http://localhost:8080/admin/keys/6f1c2a4e-9b1d-4f0a-8c3e-2d7b5a9e1f00/usage?from=2026-12-01T00:00:00Z" \
  -H "Authorization: Bearer $ADMIN_TOKEN"
```

```json
{
  "key_id": "6f1c2a4e-9b1d-4f0a-8c3e-2d7b5a9e1f00",
  "from": "2026-12-01T00:00:00Z",
  "to": "2026-12-01T13:42:10Z",
  "models": [
    {"provider":"anthropic","model":"claude-sonnet-5-5","requests":1200,"input_tokens":50400,"output_tokens":13200,"cost_usd":0.3492},
    {"provider":"openai","model":"gpt-4o-mini","requests":300,"input_tokens":12600,"output_tokens":3300,"cost_usd":0.00387}
  ],
  "total_cost_usd": 0.35307
}
```

`models` is `[]` (never null) when there is no usage. 400 `invalid_request_error` if `from` or `to` is not RFC 3339. Rows are ordered by cost descending. Cache hits and idempotent replays appear as zero-token, zero-cost rows with provider `cache` or `replay`.

## Operational endpoints

| Path | Response |
|---|---|
| `GET /healthz` | `200 {"status":"ok"}` as long as the process serves |
| `GET /readyz` | `200 {"status":"OK","checks":{"redis":"ok","postgres":"ok"}}`; `503 {"status":"Service Unavailable","checks":{"redis":"dial tcp ...","postgres":"ok"}}` when any ping fails (2s timeout) |
| `GET /metrics` | Prometheus text exposition; metric names in [architecture.md](architecture.md#metrics) |

None of these require a key. Mount them behind your ingress's internal path if the gateway is exposed publicly.

## Pointing another service at the gateway

The gateway speaks the providers' own request shapes, so any OpenAI or Anthropic SDK works by changing two settings: the base URL and the API key.

Anthropic SDK (Python):

```python
from anthropic import Anthropic
client = Anthropic(base_url="http://gateway:8080", api_key=os.environ["GW_KEY"])
# the SDK sends x-api-key; the gateway accepts it
```

OpenAI SDK (Python):

```python
from openai import OpenAI
client = OpenAI(base_url="http://gateway:8080/v1", api_key=os.environ["GW_KEY"])
# the SDK sends Authorization: Bearer; note the /v1 suffix for this SDK
```

Node (OpenAI):

```ts
const client = new OpenAI({ baseURL: "http://gateway:8080/v1", apiKey: process.env.GW_KEY });
```

Things to set on the calling side:

- Use the `model` names from `MODEL_ROUTES`; the gateway does not rewrite them, it only picks the provider.
- Send `Idempotency-Key` on non-streaming calls you might retry (most SDKs support `extra_headers` / `defaultHeaders`).
- Add `X-Gateway-Cache: true` only for prompts where a near-duplicate answer is acceptable.
- Expect 429 with `Retry-After` and 502 as retryable; treat 400 `guard_blocked` as final.
- Pass your own `X-Request-ID` to correlate logs across services.
