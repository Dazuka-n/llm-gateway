# ADR-006: Retry with exponential backoff and jitter; idempotency keys on non-streaming requests

Status: Accepted · Date: 2026-12-01

## Context
Transient upstream failures (429, 529, connection resets) are common and
usually clear within seconds. Naive immediate retries from many clients
synchronise into thundering herds. A retry that succeeds after the client gave
up can also double-charge a key for a completion nobody received.

## Options considered
1. **No retries; fail fast and let clients retry.** Pushes complexity to every
   client; most will retry badly.
2. **Fixed-interval retries.** Synchronised retry storms.
3. **Exponential backoff with full jitter, capped attempts, retry budget per
   upstream, and idempotency keys so a retried request is deduplicated.**

## Decision
Option 3. `internal/upstream` retries up to `RETRY_MAX_ATTEMPTS` (default 3) on
429/5xx/529/connection errors with `base * 2^n` plus full jitter, capped at
`RETRY_MAX_BACKOFF`. Retries never cross providers; cross-provider fallback is
the router's job (ADR-003) so the two policies stay readable.

Clients may send `Idempotency-Key`. For non-streaming requests the gateway stores
the finished response under that key in Redis for `IDEMPOTENCY_TTL` (default 24h)
and returns it on replay, with `X-Gateway-Idempotent-Replay: true`. Streaming
requests are not stored (a replayed stream is not a stream), and the header is
ignored for them with a warning log.

## Consequences
+ Retry storms are smoothed; the k6 chaos scenario shows the fallback path
  absorbing a flapping upstream.
+ A client that times out and retries with the same key gets the original answer
  and is billed once.
- Idempotency storage costs one Redis write per non-streaming request; bodies are
  capped at `IDEMPOTENCY_MAX_BODY_BYTES` and larger responses are not stored.
