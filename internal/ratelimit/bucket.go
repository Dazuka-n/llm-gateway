package ratelimit

import "math"

// bucket is the in-memory mirror of one Redis hash `rl:{key}:{dimension}`.
// The Lua script in bucket.lua implements exactly these two functions; the
// unit tests exercise this Go version, the integration tests the Lua.
type bucket struct {
	tokens float64
	lastMs int64
	fresh  bool // true when the hash did not exist yet
}

// refill returns the token count after adding elapsed*rate, capped at burst.
// A fresh bucket starts full.
func refill(b bucket, nowMs int64, ratePerMs, burst float64) float64 {
	if b.fresh {
		return burst
	}
	elapsed := nowMs - b.lastMs
	if elapsed < 0 {
		elapsed = 0
	}
	return math.Min(burst, b.tokens+float64(elapsed)*ratePerMs)
}

// take tries to remove cost tokens. On refusal it returns how many ms until
// enough tokens will have accrued.
func take(tokens, cost, ratePerMs float64) (allowed bool, remaining float64, retryAfterMs int64) {
	if tokens >= cost {
		return true, tokens - cost, 0
	}
	if ratePerMs <= 0 {
		return false, tokens, math.MaxInt32
	}
	return false, tokens, int64(math.Ceil((cost - tokens) / ratePerMs))
}

// perMinuteRate converts a per-minute limit into tokens per millisecond.
func perMinuteRate(limit int) float64 {
	return float64(limit) / float64(minuteMs)
}

const minuteMs = 60_000
