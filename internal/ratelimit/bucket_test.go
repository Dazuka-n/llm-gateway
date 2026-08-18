package ratelimit

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRefill(t *testing.T) {
	t.Parallel()
	rate := perMinuteRate(60) // 1 token per second = 0.001 per ms
	cases := []struct {
		name  string
		b     bucket
		nowMs int64
		burst float64
		want  float64
	}{
		{"fresh bucket starts full", bucket{fresh: true}, 1000, 60, 60},
		{"refills by elapsed*rate", bucket{tokens: 10, lastMs: 0}, 5000, 60, 15},
		{"capped at burst", bucket{tokens: 59, lastMs: 0}, 60_000, 60, 60},
		{"clock went backwards: no refill", bucket{tokens: 10, lastMs: 5000}, 1000, 60, 10},
		{"debt from reconcile refills from negative", bucket{tokens: -5, lastMs: 0}, 10_000, 60, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.InDelta(t, tc.want, refill(tc.b, tc.nowMs, rate, tc.burst), 1e-9)
		})
	}
}

func TestTake(t *testing.T) {
	t.Parallel()
	rate := perMinuteRate(600) // 10 per second = 0.01 per ms
	cases := []struct {
		name      string
		tokens    float64
		cost      float64
		wantOK    bool
		wantLeft  float64
		wantRetry int64
	}{
		{"enough tokens", 10, 3, true, 7, 0},
		{"exactly enough", 3, 3, true, 0, 0},
		{"short by 5 tokens waits 500ms", 5, 10, false, 5, 500},
		{"fractional shortfall rounds up", 9.995, 10, false, 9.995, 1},
		{"negative balance", -2, 1, false, -2, 300},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ok, left, retry := take(tc.tokens, tc.cost, rate)
			require.Equal(t, tc.wantOK, ok)
			require.InDelta(t, tc.wantLeft, left, 1e-9)
			require.Equal(t, tc.wantRetry, retry)
		})
	}
	_, _, retry := take(0, 1, 0)
	require.Greater(t, retry, int64(0), "zero rate never refills")
}

func TestBurstSequence(t *testing.T) {
	t.Parallel()
	// 5 requests per minute: 5 succeed immediately, 6th waits 12s, then 1 succeeds after 12s.
	const rpm = 5
	rate := perMinuteRate(rpm)
	b := bucket{fresh: true}
	now := int64(0)
	for i := 0; i < rpm; i++ {
		tokens := refill(b, now, rate, rpm)
		ok, left, _ := take(tokens, 1, rate)
		require.True(t, ok, "request %d", i)
		b = bucket{tokens: left, lastMs: now}
	}
	ok, _, retry := take(refill(b, now, rate, rpm), 1, rate)
	require.False(t, ok)
	require.Equal(t, int64(12_000), retry)
	now += retry
	ok, _, _ = take(refill(b, now, rate, rpm), 1, rate)
	require.True(t, ok)
}

func TestEstimateTokens(t *testing.T) {
	t.Parallel()
	require.Equal(t, 1, EstimateTokens(nil))
	require.Equal(t, 25, EstimateTokens(make([]byte, 100)))
}
