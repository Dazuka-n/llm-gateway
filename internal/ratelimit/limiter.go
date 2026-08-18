// Package ratelimit is the per-key token bucket in Redis (ADR-002): two
// buckets per key (requests/min, tokens/min) charged atomically by one Lua call.
package ratelimit

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/krishnanagpal/llm-gateway/internal/metrics"
)

//go:embed bucket.lua
var bucketLua string

//go:embed adjust.lua
var adjustLua string

const (
	// bucketTTL is long enough for an idle bucket to be full again when it
	// expires, so expiry and refill are indistinguishable.
	bucketTTL = 2 * time.Minute
	// requestCost is the number of request tokens one call consumes.
	requestCost = 1
	// EstimateBytesPerToken is the pre-request token estimate divisor.
	EstimateBytesPerToken = 4
)

// ErrUnavailable is returned in fail-closed mode when Redis cannot be reached.
var ErrUnavailable = errors.New("rate limiter unavailable")

// Limits are a key's per-minute budgets.
type Limits struct {
	RPM int
	TPM int
}

// Decision is the limiter's answer.
type Decision struct {
	Allowed bool
	// RetryAfter is how long the client should wait; zero when allowed.
	RetryAfter time.Duration
	// Limit names the exhausted bucket: "requests" or "tokens".
	Limit string
}

// Limiter charges buckets in Redis.
type Limiter struct {
	rdb      redis.Scripter
	bucket   *redis.Script
	adjust   *redis.Script
	failOpen bool
	log      *slog.Logger
	now      func() time.Time
}

// New returns a Limiter. With failOpen, Redis errors allow the request and
// are counted as fail_open; otherwise they return ErrUnavailable.
func New(rdb redis.Scripter, failOpen bool, log *slog.Logger) *Limiter {
	if log == nil {
		log = slog.Default()
	}
	return &Limiter{
		rdb:      rdb,
		bucket:   redis.NewScript(bucketLua), // EVALSHA with SCRIPT LOAD fallback
		adjust:   redis.NewScript(adjustLua),
		failOpen: failOpen,
		log:      log,
		now:      time.Now,
	}
}

// EstimateTokens is the pre-request estimate: body bytes / 4.
func EstimateTokens(body []byte) int {
	n := len(body) / EstimateBytesPerToken
	if n < 1 {
		n = 1
	}
	return n
}

func keys(keyID string) []string {
	return []string{"rl:" + keyID + ":requests", "rl:" + keyID + ":tokens"}
}

// Allow charges one request and estTokens tokens against keyID's buckets.
func (l *Limiter) Allow(ctx context.Context, keyID string, lim Limits, estTokens int) (Decision, error) {
	res, err := l.bucket.Run(ctx, l.rdb, keys(keyID),
		perMinuteRate(lim.RPM), lim.RPM, requestCost,
		perMinuteRate(lim.TPM), lim.TPM, estTokens,
		l.now().UnixMilli(), bucketTTL.Milliseconds(),
	).Slice()
	if err != nil {
		if l.failOpen {
			metrics.RateLimitDecisions.WithLabelValues(metrics.DecisionFailOpen).Inc()
			l.log.Warn("rate limiter failing open", "key_id", keyID, "err", err) // ADR-002
			return Decision{Allowed: true}, nil
		}
		metrics.RateLimitDecisions.WithLabelValues(metrics.DecisionFailClosed).Inc()
		return Decision{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(res) != 3 {
		return Decision{}, fmt.Errorf("%w: unexpected script reply %v", ErrUnavailable, res)
	}
	allowed, _ := res[0].(int64)
	retryMs, _ := res[1].(int64)
	which, _ := res[2].(string)
	if allowed == 1 {
		metrics.RateLimitDecisions.WithLabelValues(metrics.DecisionAllowed).Inc()
		return Decision{Allowed: true}, nil
	}
	metrics.RateLimitDecisions.WithLabelValues(metrics.DecisionLimited).Inc()
	return Decision{RetryAfter: time.Duration(retryMs) * time.Millisecond, Limit: which}, nil
}

// Reconcile corrects the token bucket once the real usage is known
// (ADR-002/ADR-004): refunds an over-estimate or charges an under-estimate.
func (l *Limiter) Reconcile(ctx context.Context, keyID string, lim Limits, estimated, actual int) error {
	delta := estimated - actual
	if delta == 0 {
		return nil
	}
	if err := l.adjust.Run(ctx, l.rdb, keys(keyID)[1:], delta, lim.TPM).Err(); err != nil {
		return fmt.Errorf("reconciling tokens for %s: %w", keyID, err)
	}
	return nil
}
