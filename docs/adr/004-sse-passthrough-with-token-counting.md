# ADR-004: Stream SSE through untouched, count tokens from the final usage event

Status: Accepted · Date: 2026-12-01

## Context
Clients expect the provider's exact streaming format (Anthropic `message_start`
... `message_delta` events, OpenAI `data: {...}` chunks). The gateway must
still know how many tokens each request used, per key, for billing and for the
token-bucket reconciliation (ADR-002), without buffering the whole response.

## Options considered
1. **Buffer, count, then send.** Simple, destroys the point of streaming.
2. **Tokenise the text deltas in the gateway.** Needs a tokenizer per provider,
   CPU on the hot path, and still disagrees with what the provider bills.
3. **Pass bytes through, parse events on the side, read the provider's own usage
   fields.** Anthropic sends `usage` in `message_start` (input) and
   `message_delta` (output); OpenAI sends a final chunk with `usage` when
   `stream_options.include_usage` is set.

## Decision
Option 3. `internal/stream` wraps the upstream body in a `bufio.Scanner` split
on SSE frames, writes each frame to the client and flushes immediately, and
feeds each frame to a per-provider `UsageParser` that extracts token counts.
If the stream ends without a usage event (client disconnect, upstream error) the
estimate from the request is kept and marked `estimated=true` in the meter row.

For OpenAI-compatible upstreams the gateway injects
`stream_options.include_usage: true` into the request body so a usage chunk always
arrives.

## Consequences
+ Zero added latency per chunk beyond the flush; byte-exact passthrough.
+ Billing matches the provider's own numbers.
- The gateway must understand each provider's event shape; that lives in one small
  file per provider under `internal/stream`.
- Client disconnects mid-stream cancel the upstream context, which stops the
  provider billing further output; the meter records what was seen.
