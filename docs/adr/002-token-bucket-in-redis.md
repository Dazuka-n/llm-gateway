# ADR-002: Per-key token-bucket rate limiting in Redis via an atomic Lua script

Status: Accepted · Date: 2026-12-01

## Context
Each API key has a requests-per-minute and a tokens-per-minute budget. The
gateway must run as several replicas behind a load balancer, so a limiter that
lives in process memory would give each key N times its quota and would reset on
every deploy.

## Options considered
1. **In-process token bucket** (`golang.org/x/time/rate`). Fastest, zero
   dependencies, wrong as soon as there are two replicas.
2. **Redis INCR + EXPIRE fixed window.** Simple, but allows 2x bursts at window
   edges and needs two round trips.
3. **Redis token bucket in a Lua script.** One round trip, atomic refill-and-take,
   state survives restarts, every replica sees the same bucket.
4. **Sticky sessions so each key always hits one replica.** Pushes the problem
   into the load balancer and breaks on scale-in.

## Decision
Option 3. `internal/ratelimit` ships `bucket.lua` (keys: `rl:{key}:{dimension}`,
fields: tokens, last refill timestamp) loaded with `SCRIPT LOAD` and called by
`EVALSHA`. Two buckets per key: requests and tokens. The token bucket is charged
an estimate up front (prompt tokens) and reconciled after the response when the
real usage is known.

## Consequences
+ The gateway is stateless; horizontal scaling is "run more replicas".
+ One Redis call per request on the hot path, ~0.3 ms on a local network.
- Redis is now on the critical path. `internal/ratelimit` has a configurable
  fail-open/fail-closed switch; default is fail-open with a metric and a log line,
  because refusing all traffic on a Redis blip is worse than briefly exceeding a quota.
- Token reconciliation after streaming means a request can go slightly over its
  budget before the bucket catches up. Documented, measured, accepted.
