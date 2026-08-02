# ADR-003: Circuit breaker per upstream provider, with half-open probes

Status: Accepted · Date: 2026-12-01

## Context
Upstream LLM providers fail in bursts: a 529 overload or a regional outage lasts
minutes. Retrying every request against a dead upstream adds latency, burns the
retry budget and delays the fallback that would have succeeded.

## Options considered
1. **Retries only.** Every request pays the full timeout before falling back.
2. **Health-check polling.** Separate goroutine pings each provider; misses
   partial failures (one model down, others fine) and costs money per probe.
3. **Circuit breaker driven by real traffic.** Trip after N consecutive failures
   (or a failure ratio over a window), open for a cooldown, then let one probe
   request through (half-open); close on success, reopen on failure.

## Decision
Option 3, implemented in `internal/breaker` with three states (`closed`,
`open`, `half-open`), consecutive-failure threshold and open duration from
config, keyed by provider. `internal/router` skips open breakers when ordering
fallbacks and surfaces the state in `/metrics` (`gateway_breaker_state{provider}`).

Only responses that indicate upstream trouble count as failures: 5xx, 429, 529,
connection errors and timeouts. 4xx caused by the client (400, 401, 404) do not
trip the breaker.

## Consequences
+ Fallback becomes immediate while the primary is open; no wasted timeouts.
+ Vocabulary that maps directly onto distributed-systems interview questions, and
  the code is small enough to read in one sitting.
- Thresholds are per replica, not shared via Redis. Each replica learns on its own
  traffic; with few replicas this is fine and avoids another hot-path Redis call.
