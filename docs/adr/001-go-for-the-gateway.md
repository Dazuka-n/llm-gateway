# ADR-001: Write the gateway in Go

Status: Accepted · Date: 2026-12-01

## Context
The gateway is a reverse proxy: every request is I/O-bound, most are streamed
(Server-Sent Events), and the interesting work is concurrency: fan-out to
upstreams, per-key rate limits, timeouts, retries. The rest of the portfolio is
Python (FastAPI), so this is a deliberate second language.

## Options considered
1. **Python (FastAPI + httpx).** Same stack as the other services. Async works, but
   SSE passthrough with token counting per chunk and tens of thousands of
   concurrent streams means a lot of memory per connection and GIL contention
   for the CPU parts (JSON parsing, regex guards).
2. **Go.** Goroutines map one-to-one onto "one upstream stream per client
   stream"; `net/http` streams natively; a single static binary; ~10 MB RSS idle.
3. **Rust (axum/hyper).** Best raw numbers, slowest to write, and the gateway's
   bottleneck is the upstream LLM, not the proxy.

## Decision
Go 1.23, standard library `net/http` with `chi` for routing, `go-redis`, `pgx`,
`prometheus/client_golang`. No framework beyond that.

## Consequences
+ Streaming passthrough is a loop over `bufio.Scanner` on the upstream body writing
  to a flushed `http.ResponseWriter`; no async machinery to fight.
+ Load test numbers (`infra/k6`) are the headline: throughput and p99 overhead on a
  1-vCPU container.
- A second language in the portfolio means a second lint/test/CI setup; the Makefile
  targets are kept identical to the Python repos on purpose.
