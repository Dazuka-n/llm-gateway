// Package meter records one usage_events row per request through a buffered
// channel and a batch writer so the request path never blocks on Postgres.
package meter

import (
	"context"
	"log/slog"
	"time"
)

// Event is one usage_events row.
type Event struct {
	TS           time.Time
	KeyID        string
	Provider     string
	Model        string
	InputTokens  int
	OutputTokens int
	Estimated    bool
	CostUSD      float64
	LatencyMS    int64
	Status       int
	RequestID    string
}

// Sink receives batches of events (consumer-defined; PgSink in production).
type Sink interface {
	WriteBatch(ctx context.Context, events []Event) error
}

// flushTimeout bounds the final flush during shutdown.
const flushTimeout = 5 * time.Second

// Meter buffers events and flushes them every interval or batchSize rows.
type Meter struct {
	ch       chan Event
	sink     Sink
	interval time.Duration
	batch    int
	log      *slog.Logger
}

// New returns a Meter with a buffer of bufferSize events. Run must be started
// by the owner (cmd/gateway) for events to be written.
func New(sink Sink, interval time.Duration, batchSize, bufferSize int, log *slog.Logger) *Meter {
	if log == nil {
		log = slog.Default()
	}
	return &Meter{ch: make(chan Event, bufferSize), sink: sink, interval: interval, batch: batchSize, log: log}
}

// Record enqueues an event without blocking; when the buffer is full the
// event is dropped and logged rather than slowing the request.
func (m *Meter) Record(ev Event) {
	if ev.TS.IsZero() {
		ev.TS = time.Now()
	}
	select {
	case m.ch <- ev:
	default:
		m.log.Error("meter buffer full, dropping usage event", "request_id", ev.RequestID, "key_id", ev.KeyID)
	}
}

// Run is the batch writer. It returns after ctx is cancelled and the
// remaining buffered events have been flushed.
func (m *Meter) Run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	buf := make([]Event, 0, m.batch)

	flush := func(ctx context.Context) {
		if len(buf) == 0 {
			return
		}
		if err := m.sink.WriteBatch(ctx, buf); err != nil {
			m.log.Error("writing usage events", "count", len(buf), "err", err)
		}
		buf = buf[:0]
	}

	for {
		select {
		case ev := <-m.ch:
			buf = append(buf, ev)
			if len(buf) >= m.batch {
				flush(ctx)
			}
		case <-ticker.C:
			flush(ctx)
		case <-ctx.Done():
			// Drain what is already queued, then flush with a fresh context.
			for {
				select {
				case ev := <-m.ch:
					buf = append(buf, ev)
					continue
				default:
				}
				break
			}
			fctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
			flush(fctx)
			cancel()
			return
		}
	}
}
