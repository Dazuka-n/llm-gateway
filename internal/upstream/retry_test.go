package upstream

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBackoffBounds(t *testing.T) {
	t.Parallel()
	const base, max = 100 * time.Millisecond, time.Second
	cases := []struct {
		attempt int
		ceiling time.Duration
	}{
		{0, 100 * time.Millisecond},
		{1, 200 * time.Millisecond},
		{2, 400 * time.Millisecond},
		{3, 800 * time.Millisecond},
		{4, time.Second},  // capped
		{40, time.Second}, // no overflow
	}
	for _, tc := range cases {
		require.Equal(t, time.Duration(0), Backoff(tc.attempt, base, max, 0), "attempt %d rnd=0", tc.attempt)
		require.Equal(t, tc.ceiling/2, Backoff(tc.attempt, base, max, 0.5), "attempt %d rnd=0.5", tc.attempt)
		got := Backoff(tc.attempt, base, max, 0.999999)
		require.Less(t, got, tc.ceiling, "attempt %d must stay below ceiling", tc.attempt)
		require.GreaterOrEqual(t, got, time.Duration(0))
	}
	require.Equal(t, time.Duration(0), Backoff(3, 0, max, 0.9), "zero base disables backoff")
}

func TestRetryable(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]bool{
		200: false, 400: false, 401: false, 404: false, 422: false,
		429: true, 500: true, 502: true, 503: true, 529: true,
	} {
		require.Equal(t, want, Retryable(status), "status %d", status)
	}
}
