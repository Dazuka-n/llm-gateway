package breaker

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type step struct {
	op      string // allow, success, failure, advance
	advance time.Duration
	want    bool   // for allow
	state   *State // expected state after step, nil = don't check
}

func TestBreakerStateMachine(t *testing.T) {
	t.Parallel()
	const openFor = 10 * time.Second
	st := func(s State) *State { return &s }
	closed, open, half := st(Closed), st(Open), st(HalfOpen)
	cases := []struct {
		name  string
		steps []step
	}{
		{"stays closed below threshold", []step{
			{op: "failure", state: closed},
			{op: "failure", state: closed},
			{op: "allow", want: true, state: closed},
		}},
		{"opens at threshold and rejects", []step{
			{op: "failure"}, {op: "failure"}, {op: "failure", state: open},
			{op: "allow", want: false, state: open},
		}},
		{"success resets consecutive count", []step{
			{op: "failure"}, {op: "failure"}, {op: "success", state: closed},
			{op: "failure"}, {op: "failure", state: closed},
		}},
		{"half-open admits one probe then closes on success", []step{
			{op: "failure"}, {op: "failure"}, {op: "failure", state: open},
			{op: "advance", advance: openFor},
			{op: "allow", want: true, state: half},
			{op: "allow", want: false, state: half},
			{op: "success", state: closed},
			{op: "allow", want: true, state: closed},
		}},
		{"half-open probe failure reopens", []step{
			{op: "failure"}, {op: "failure"}, {op: "failure", state: open},
			{op: "advance", advance: openFor},
			{op: "allow", want: true, state: half},
			{op: "failure", state: open},
			{op: "allow", want: false, state: open},
			{op: "advance", advance: openFor},
			{op: "allow", want: true, state: half},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Unix(0, 0)
			b := NewWithClock(3, openFor, func() time.Time { return now })
			for i, s := range tc.steps {
				switch s.op {
				case "allow":
					require.Equal(t, s.want, b.Allow(), "step %d allow", i)
				case "success":
					b.Success()
				case "failure":
					b.Failure()
				case "advance":
					now = now.Add(s.advance)
					continue
				}
				if s.state != nil {
					require.Equal(t, *s.state, b.State(), "step %d state", i)
				}
			}
		})
	}
}

func TestStateString(t *testing.T) {
	t.Parallel()
	require.Equal(t, "closed", Closed.String())
	require.Equal(t, "open", Open.String())
	require.Equal(t, "half-open", HalfOpen.String())
}
