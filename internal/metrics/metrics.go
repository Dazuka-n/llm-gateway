// Package metrics holds the Prometheus collectors for the gateway. It is the
// only package allowed to hold global state (CONTRIBUTING.md: "No global state
// except metrics collectors").
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Label values shared between packages so dashboards see one vocabulary.
const (
	DirectionInput  = "input"
	DirectionOutput = "output"

	DecisionAllowed    = "allowed"
	DecisionLimited    = "limited"
	DecisionFailOpen   = "fail_open"
	DecisionFailClosed = "fail_closed"

	CacheHit      = "hit"
	CacheMiss     = "miss"
	CacheStore    = "store"
	CacheDisabled = "disabled"
	CacheError    = "error"
)

var (
	// Requests counts finished requests by route, provider and HTTP status.
	Requests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_requests_total",
		Help: "Requests handled by the gateway.",
	}, []string{"route", "provider", "status"})

	// RequestDuration is the end-to-end latency seen by the client.
	RequestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_request_duration_seconds",
		Help:    "End-to-end request latency.",
		Buckets: prometheus.ExponentialBuckets(0.005, 2, 16),
	}, []string{"route", "provider"})

	// UpstreamDuration is the time spent waiting on the upstream provider.
	UpstreamDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_upstream_duration_seconds",
		Help:    "Time spent waiting on the upstream provider.",
		Buckets: prometheus.ExponentialBuckets(0.005, 2, 16),
	}, []string{"provider"})

	// Overhead is total request time minus upstream time: the gateway's own cost.
	Overhead = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_overhead_seconds",
		Help:    "Request duration minus upstream duration.",
		Buckets: prometheus.ExponentialBuckets(0.0001, 2, 16),
	}, []string{"route"})

	// Tokens counts input/output tokens per key, provider and model.
	Tokens = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_tokens_total",
		Help: "Tokens billed by direction.",
	}, []string{"key_id", "provider", "model", "direction"})

	// Cost accumulates USD cost per key, provider and model.
	Cost = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_cost_usd_total",
		Help: "Estimated cost in USD.",
	}, []string{"key_id", "provider", "model"})

	// RateLimitDecisions counts limiter outcomes (ADR-002).
	RateLimitDecisions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_ratelimit_decisions_total",
		Help: "Rate limiter decisions.",
	}, []string{"decision"})

	// CacheEvents counts semantic cache outcomes (ADR-005).
	CacheEvents = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_cache_events_total",
		Help: "Semantic cache events.",
	}, []string{"result"})

	// BreakerState is the circuit breaker state per provider: 0 closed, 1 half-open, 2 open (ADR-003).
	BreakerState = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_breaker_state",
		Help: "Circuit breaker state: 0 closed, 1 half-open, 2 open.",
	}, []string{"provider"})

	// GuardBlocks counts guard actions by reason.
	GuardBlocks = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_guard_blocks_total",
		Help: "Requests blocked or redacted by the guard.",
	}, []string{"reason"})

	// StreamActive is the number of SSE streams currently open.
	StreamActive = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gateway_stream_active",
		Help: "Currently active SSE streams.",
	})
)

// Handler serves the Prometheus text exposition.
func Handler() http.Handler { return promhttp.Handler() }
