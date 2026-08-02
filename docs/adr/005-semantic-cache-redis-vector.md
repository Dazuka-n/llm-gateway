# ADR-005: Semantic cache keyed by prompt embedding in Redis vector search

Status: Accepted · Date: 2026-12-01

## Context
Many requests are near-duplicates (the same support question, the same
template with one changed field). An exact-match cache on the request hash
catches almost none of them. A semantic cache catches paraphrases but needs an
embedding per request and a nearest-neighbour lookup.

## Options considered
1. **Exact hash cache.** Free, low hit rate.
2. **Semantic cache in Redis Stack (`FT.SEARCH` with HNSW vector index).** One
   store for rate limits and cache; sub-millisecond kNN at this scale.
3. **Semantic cache in Qdrant.** Already used by the RAG project; a second
   network hop and a second dependency for the gateway.

## Decision
Option 2. The gateway embeds the last user message with a small local model
served by the configured embedding endpoint (or skips caching when none is
configured), searches `cache_idx` with `KNN 1`, and returns the cached completion
when cosine similarity is above `CACHE_SIMILARITY_THRESHOLD` (default 0.95).

Caching is opt-in per request via the `X-Gateway-Cache: true` header and is
never applied to streaming requests. The header is treated as the client's
explicit ask, so `temperature` is not inspected; a client that wants variation
simply does not send the header.

## Consequences
+ Cache hits skip the upstream entirely: zero cost, ~2 ms latency.
+ Hit ratio is a metric (`gateway_cache_events_total{result}`) and a README number.
- A false positive (similar question, different intent) returns a wrong answer.
  The 0.95 threshold and the opt-in header limit the blast radius; the threshold is
  a measured knob to tune against your own traffic before enabling it by default.
- Requires Redis Stack (or Redis 8 with the search module), not plain Redis.
