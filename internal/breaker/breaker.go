// Package breaker implements a per-upstream circuit breaker (ADR-003) with
// three states: closed, open and half-open with a single probe.
package breaker

import (
	"sync"
	"time"
)

// State is the breaker state. The numeric values are exported as the
// gateway_breaker_state gauge (0 closed, 1 half-open, 2 open), so they must not be reordered.
type State int

const (
	// Closed lets every request through and counts consecutive failures.
	Closed State = iota
	// HalfOpen lets exactly one probe request through; its outcome decides.
	HalfOpen
	// Open rejects every request until the open duration has elapsed.
	Open
)

// String returns the lowercase state name used in logs.
func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	case HalfOpen:
		return "half-open"
	}
	return "unknown"
}

// Breaker is a consecutive-failure circuit breaker. It is safe for concurrent use.
type Breaker struct {
	mu        sync.Mutex
	threshold int
	openFor   time.Duration
	now       func() time.Time

	state    State
	failures int
	openedAt time.Time
	probing  bool
}

// New returns a closed breaker that opens after threshold consecutive
// failures and stays open for openFor before allowing one probe.
func New(threshold int, openFor time.Duration) *Breaker {
	return NewWithClock(threshold, openFor, time.Now)
}

// NewWithClock is New with an injectable clock for tests.
func NewWithClock(threshold int, openFor time.Duration, now func() time.Time) *Breaker {
	if threshold < 1 {
		threshold = 1
	}
	return &Breaker{threshold: threshold, openFor: openFor, now: now}
}

// Allow reports whether a request may be attempted right now. In the open
// state it transitions to half-open once the cooldown has elapsed and admits
// a single probe; further callers are rejected until Success or Failure.
func (b *Breaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case Closed:
		return true
	case Open:
		if b.now().Sub(b.openedAt) < b.openFor {
			return false
		}
		b.state = HalfOpen
		b.probing = true
		return true
	default: // HalfOpen
		if b.probing {
			return false
		}
		b.probing = true
		return true
	}
}

// Success records a successful upstream call and closes the breaker.
func (b *Breaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = Closed
	b.failures = 0
	b.probing = false
}

// Failure records an upstream failure (ADR-003: only 5xx/429/529/connection
// errors count; the caller decides what is a failure).
func (b *Breaker) Failure() {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case HalfOpen:
		b.open()
	case Closed:
		b.failures++
		if b.failures >= b.threshold {
			b.open()
		}
	}
}

func (b *Breaker) open() {
	b.state = Open
	b.openedAt = b.now()
	b.failures = 0
	b.probing = false
}

// State returns the current state without side effects.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}
