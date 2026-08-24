package meter

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeSink struct {
	mu      sync.Mutex
	batches [][]Event
}

func (f *fakeSink) WriteBatch(_ context.Context, events []Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]Event, len(events))
	copy(cp, events)
	f.batches = append(f.batches, cp)
	return nil
}

func (f *fakeSink) snapshot() (batches int, rows int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.batches {
		rows += len(b)
	}
	return len(f.batches), rows
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, 2*time.Second, 5*time.Millisecond)
}

func TestFlushOnBatchSize(t *testing.T) {
	t.Parallel()
	sink := &fakeSink{}
	m := New(sink, time.Hour, 3, 100, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()

	for i := 0; i < 7; i++ {
		m.Record(Event{RequestID: "r"})
	}
	eventually(t, func() bool { b, _ := sink.snapshot(); return b == 2 })
	_, rows := sink.snapshot()
	require.Equal(t, 6, rows, "two full batches, one row waiting")

	cancel()
	<-done
	b, rows := sink.snapshot()
	require.Equal(t, 3, b, "shutdown flushes the remainder")
	require.Equal(t, 7, rows)
}

func TestFlushOnInterval(t *testing.T) {
	t.Parallel()
	sink := &fakeSink{}
	m := New(sink, 10*time.Millisecond, 100, 100, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)

	m.Record(Event{RequestID: "a"})
	m.Record(Event{RequestID: "b"})
	eventually(t, func() bool { _, rows := sink.snapshot(); return rows == 2 })
	b, _ := sink.snapshot()
	require.Equal(t, 1, b)
	require.False(t, sink.batches[0][0].TS.IsZero(), "timestamp defaulted")
}

func TestRecordNeverBlocks(t *testing.T) {
	t.Parallel()
	m := New(&fakeSink{}, time.Hour, 100, 1, nil) // Run never started
	done := make(chan struct{})
	go func() {
		m.Record(Event{})
		m.Record(Event{}) // buffer full: dropped
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Record blocked on a full buffer")
	}
}

func TestPrices(t *testing.T) {
	t.Parallel()
	p, err := ParsePrices(`{"gpt-4o-mini":{"input":1,"output":2},"local-3b":{"input":0,"output":0}}`)
	require.NoError(t, err)
	require.InDelta(t, 1.0*500_000/1e6+2.0*250_000/1e6, p.Cost("gpt-4o-mini", 500_000, 250_000), 1e-9)
	require.Equal(t, 0.0, p.Cost("unknown-model", 100, 100))
	require.Equal(t, DefaultPrices()["claude-sonnet-5-5"], p["claude-sonnet-5-5"], "defaults kept")
	require.InDelta(t, 3*1000/1e6+15*100/1e6, p.Cost("claude-sonnet-5-5", 1000, 100), 1e-9)

	_, err = ParsePrices(`nope`)
	require.Error(t, err)
	d, err := ParsePrices("")
	require.NoError(t, err)
	require.Equal(t, DefaultPrices(), d)
}
