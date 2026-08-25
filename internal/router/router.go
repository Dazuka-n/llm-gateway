// Package router maps a model to an ordered list of providers and falls back
// across them, skipping open circuit breakers (ADR-003). Retries within one
// provider are the provider's job (ADR-006); this package never retries.
package router

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/krishnanagpal/llm-gateway/internal/breaker"
	"github.com/krishnanagpal/llm-gateway/internal/metrics"
	"github.com/krishnanagpal/llm-gateway/internal/upstream"
)

// DefaultRoute is the MODEL_ROUTES key used for models not listed explicitly.
const DefaultRoute = "*"

// Sentinel errors mapped to HTTP statuses by the server.
var (
	ErrNoRoute   = errors.New("no route for model")
	ErrAllFailed = errors.New("all providers failed")
)

// Provider is what the router needs from an upstream (consumer-defined).
type Provider interface {
	Name() string
	Shape() upstream.Shape
	Do(ctx context.Context, req upstream.Request) (*http.Response, int, error)
}

// Breaker is what the router needs from a circuit breaker (consumer-defined).
type Breaker interface {
	Allow() bool
	Success()
	Failure()
	State() breaker.State
}

// Result is a successful upstream response plus routing metadata.
type Result struct {
	Resp     *http.Response
	Provider string
	Shape    upstream.Shape
	Attempts int
}

// Router holds the routing table.
type Router struct {
	routes    map[string][]string
	providers map[string]Provider
	breakers  map[string]Breaker
	log       *slog.Logger
}

// New builds a Router. Every provider name in routes must exist in providers
// and breakers.
func New(routes map[string][]string, providers map[string]Provider, breakers map[string]Breaker, log *slog.Logger) (*Router, error) {
	if log == nil {
		log = slog.Default()
	}
	for model, names := range routes {
		for _, n := range names {
			if _, ok := providers[n]; !ok {
				return nil, fmt.Errorf("route %q: unknown provider %q", model, n)
			}
			if _, ok := breakers[n]; !ok {
				return nil, fmt.Errorf("route %q: no breaker for provider %q", model, n)
			}
		}
	}
	for name, b := range breakers {
		metrics.BreakerState.WithLabelValues(name).Set(float64(b.State()))
	}
	return &Router{routes: routes, providers: providers, breakers: breakers, log: log}, nil
}

// Candidates returns the configured provider order for model (or the default route).
func (r *Router) Candidates(model string) []string {
	if names, ok := r.routes[model]; ok {
		return names
	}
	return r.routes[DefaultRoute]
}

// Route tries each candidate provider in order. Providers whose breaker is
// open are skipped; a provider that exhausts its retries (upstream.ErrUnavailable)
// trips its breaker and the next one is tried. Streaming requests skip
// providers of a different shape because cross-shape SSE translation is not
// supported (see upstream.Translate).
func (r *Router) Route(ctx context.Context, req upstream.Request) (*Result, error) {
	names := r.Candidates(req.Model)
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoRoute, req.Model)
	}
	attempts := 0
	var errs []error
	for _, name := range names {
		p, b := r.providers[name], r.breakers[name]
		if req.Stream && p.Shape() != req.Shape {
			r.log.Debug("skipping provider: cross-shape streaming unsupported", "provider", name, "model", req.Model)
			continue
		}
		if !b.Allow() {
			r.log.Debug("skipping provider: breaker open", "provider", name, "model", req.Model) // ADR-003
			errs = append(errs, fmt.Errorf("%s: breaker open", name))
			continue
		}
		resp, n, err := p.Do(ctx, req)
		attempts += n
		if err == nil {
			b.Success()
			r.setGauge(name, b)
			return &Result{Resp: resp, Provider: name, Shape: p.Shape(), Attempts: attempts}, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("routing %s: %w", req.Model, ctx.Err())
		}
		if errors.Is(err, upstream.ErrUnavailable) {
			b.Failure()
			r.setGauge(name, b)
		}
		errs = append(errs, err)
		r.log.Warn("provider failed, falling back", "provider", name, "model", req.Model, "err", err)
	}
	return nil, fmt.Errorf("%w for %s (%d attempts): %w", ErrAllFailed, req.Model, attempts, errors.Join(errs...))
}

func (r *Router) setGauge(name string, b Breaker) {
	metrics.BreakerState.WithLabelValues(name).Set(float64(b.State()))
}
