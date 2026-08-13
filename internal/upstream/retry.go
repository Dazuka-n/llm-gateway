package upstream

import (
	"net/http"
	"time"
)

// StatusOverloaded is Anthropic's non-standard "overloaded" status.
const StatusOverloaded = 529

// RetryPolicy configures exponential backoff with full jitter (ADR-006).
type RetryPolicy struct {
	// MaxAttempts is the total number of attempts including the first.
	MaxAttempts int
	// BaseBackoff is the backoff ceiling for the first retry; doubles per retry.
	BaseBackoff time.Duration
	// MaxBackoff caps the ceiling.
	MaxBackoff time.Duration
}

// Retryable reports whether an upstream status indicates transient trouble
// worth retrying and worth counting against the breaker (ADR-003, ADR-006):
// 429, 529 and any 5xx. Client-caused 4xx are never retried.
func Retryable(status int) bool {
	return status == http.StatusTooManyRequests || status == StatusOverloaded || status >= 500
}

// Backoff returns the sleep before retry number attempt (0-based) using
// "full jitter": uniform in [0, min(max, base*2^attempt)). rnd must be in [0,1).
func Backoff(attempt int, base, max time.Duration, rnd float64) time.Duration {
	if base <= 0 {
		return 0
	}
	ceiling := base
	for i := 0; i < attempt; i++ {
		ceiling *= 2
		if ceiling >= max || ceiling <= 0 {
			ceiling = max
			break
		}
	}
	if ceiling > max {
		ceiling = max
	}
	return time.Duration(float64(ceiling) * rnd)
}
