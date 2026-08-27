// Package server wires the HTTP routes and the middleware chain:
// request id -> access log -> metrics -> auth -> guard -> rate limit ->
// idempotency -> semantic cache -> router. Every dependency is an interface
// defined here (consumer-defined), so the package is testable without Redis
// or Postgres.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/krishnanagpal/llm-gateway/internal/auth"
	"github.com/krishnanagpal/llm-gateway/internal/guard"
	"github.com/krishnanagpal/llm-gateway/internal/idempotency"
	"github.com/krishnanagpal/llm-gateway/internal/meter"
	"github.com/krishnanagpal/llm-gateway/internal/metrics"
	"github.com/krishnanagpal/llm-gateway/internal/ratelimit"
	"github.com/krishnanagpal/llm-gateway/internal/router"
	"github.com/krishnanagpal/llm-gateway/internal/upstream"
)

// Response headers set by the gateway.
const (
	HeaderRequestID  = "X-Request-ID"
	HeaderProvider   = "X-Gateway-Provider"
	HeaderAttempts   = "X-Gateway-Attempts"
	HeaderUpstreamMs = "X-Gateway-Upstream-Ms"
)

// Authenticator resolves client keys.
type Authenticator interface {
	Authenticate(ctx context.Context, plaintext string) (auth.Key, error)
}

// Limiter is the per-key rate limiter (ADR-002).
type Limiter interface {
	Allow(ctx context.Context, keyID string, lim ratelimit.Limits, estTokens int) (ratelimit.Decision, error)
	Reconcile(ctx context.Context, keyID string, lim ratelimit.Limits, estimated, actual int) error
}

// Guard is the PII / prompt-injection pre-filter.
type Guard interface {
	Check(body []byte) ([]byte, guard.Result, error)
}

// Idempotency stores non-streaming responses (ADR-006).
type Idempotency interface {
	Lookup(ctx context.Context, keyID, idemKey string) (*idempotency.Stored, bool, error)
	Save(ctx context.Context, keyID, idemKey string, s idempotency.Stored) error
}

// Cache is the semantic cache (ADR-005).
type Cache interface {
	Lookup(ctx context.Context, model, prompt string) ([]byte, bool, error)
	Store(ctx context.Context, model, prompt string, resp []byte) error
}

// Router picks and calls an upstream provider.
type Router interface {
	Route(ctx context.Context, req upstream.Request) (*router.Result, error)
}

// Meter records usage events.
type Meter interface {
	Record(ev meter.Event)
}

// KeyAdmin creates API keys.
type KeyAdmin interface {
	Create(ctx context.Context, name string, rpm, tpm int) (auth.Key, string, error)
}

// UsageReader answers the admin usage report.
type UsageReader interface {
	UsageByModel(ctx context.Context, keyID string, from, to time.Time) ([]meter.ModelUsage, error)
}

// Pinger checks one dependency for /readyz.
type Pinger func(ctx context.Context) error

// Deps are the server's collaborators. Idempotency and Cache may be nil, which
// disables those middlewares.
type Deps struct {
	Auth        Authenticator
	Limiter     Limiter
	Guard       Guard
	Idempotency Idempotency
	Cache       Cache
	Router      Router
	Meter       Meter
	Keys        KeyAdmin
	Usage       UsageReader
	Ready       map[string]Pinger
	Prices      meter.Prices
	Log         *slog.Logger
}

// Options are the plain settings the server needs.
type Options struct {
	AdminToken    string
	MaxBodyBytes  int64
	DefaultLimits ratelimit.Limits
}

// Server is the HTTP front end.
type Server struct {
	d   Deps
	o   Options
	mux *chi.Mux
}

// New builds the route table.
func New(d Deps, o Options) *Server {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	s := &Server{d: d, o: o, mux: chi.NewRouter()}
	m := s.mux
	m.Use(s.requestID, s.accessLog, s.metrics)

	m.Get("/healthz", s.healthz)
	m.Get("/readyz", s.readyz)
	m.Method(http.MethodGet, "/metrics", metrics.Handler())

	m.Group(func(g chi.Router) {
		g.Use(s.authenticate, s.guardBody, s.rateLimit, s.idempotent, s.cached)
		g.Post("/v1/chat/completions", s.handleChat(upstream.ShapeOpenAI))
		g.Post("/v1/messages", s.handleChat(upstream.ShapeAnthropic))
	})

	m.Group(func(g chi.Router) {
		g.Use(s.adminAuth)
		g.Post("/admin/keys", s.createKey)
		g.Get("/admin/keys/{id}/usage", s.keyUsage)
	})
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readyz is 200 only when every dependency pings OK.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	const pingTimeout = 2 * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	status := http.StatusOK
	checks := map[string]string{}
	for name, ping := range s.d.Ready {
		if err := ping(ctx); err != nil {
			status = http.StatusServiceUnavailable
			checks[name] = err.Error()
			continue
		}
		checks[name] = "ok"
	}
	writeJSON(w, status, map[string]any{"status": http.StatusText(status), "checks": checks})
}
