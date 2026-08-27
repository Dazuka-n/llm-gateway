package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/krishnanagpal/llm-gateway/internal/auth"
	"github.com/krishnanagpal/llm-gateway/internal/cache"
	"github.com/krishnanagpal/llm-gateway/internal/guard"
	"github.com/krishnanagpal/llm-gateway/internal/idempotency"
	"github.com/krishnanagpal/llm-gateway/internal/ids"
	"github.com/krishnanagpal/llm-gateway/internal/metrics"
	"github.com/krishnanagpal/llm-gateway/internal/ratelimit"
)

// requestID honours an incoming X-Request-ID or generates one, and creates
// the per-request state everything downstream reads.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if id == "" {
			id = ids.UUID()
		}
		w.Header().Set(HeaderRequestID, id)
		sw := &statusWriter{ResponseWriter: w}
		st := &state{requestID: id, start: time.Now(), sw: sw}
		next.ServeHTTP(sw, r.WithContext(withState(r.Context(), st)))
	})
}

// accessLog writes one slog JSON line per request.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		st := stateFrom(r.Context())
		s.d.Log.Info("request",
			"request_id", st.requestID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", st.sw.status,
			"duration_ms", time.Since(st.start).Milliseconds(),
			"upstream_ms", st.upstream.Milliseconds(),
			"key_id", st.key.ID,
			"provider", st.provider,
			"model", st.info.Model,
			"stream", st.info.Stream,
		)
	})
}

// metrics records request counts and the three latency histograms.
func (s *Server) metrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		st := stateFrom(r.Context())
		route := r.URL.Path
		if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
			route = rc.RoutePattern()
		}
		provider := st.provider
		if provider == "" {
			provider = "none"
		}
		total := time.Since(st.start)
		metrics.Requests.WithLabelValues(route, provider, strconv.Itoa(st.sw.status)).Inc()
		metrics.RequestDuration.WithLabelValues(route, provider).Observe(total.Seconds())
		if st.upstream > 0 {
			metrics.UpstreamDuration.WithLabelValues(provider).Observe(st.upstream.Seconds())
		}
		metrics.Overhead.WithLabelValues(route).Observe(math.Max(0, (total - st.upstream).Seconds()))
	})
}

// authenticate resolves the gateway key from Authorization: Bearer or x-api-key.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := auth.FromRequest(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication_error", "missing API key")
			return
		}
		key, err := s.d.Auth.Authenticate(r.Context(), token)
		switch {
		case err == nil:
		case errors.Is(err, auth.ErrInvalidKey), errors.Is(err, auth.ErrNotFound):
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid API key")
			return
		case errors.Is(err, auth.ErrDisabled):
			writeError(w, http.StatusForbidden, "permission_error", "API key disabled")
			return
		default:
			s.d.Log.Error("auth lookup failed", "err", err, "request_id", stateFrom(r.Context()).requestID)
			writeError(w, http.StatusServiceUnavailable, "api_error", "authentication backend unavailable")
			return
		}
		stateFrom(r.Context()).key = key
		next.ServeHTTP(w, r)
	})
}

// guardBody reads the body once, extracts model/stream/prompt and runs the
// PII + injection guard, replacing the body if redaction rewrote it.
func (s *Server) guardBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateFrom(r.Context())
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.o.MaxBodyBytes))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_request_error", "could not read request body")
			return
		}
		info, err := parseInfo(body)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		body, res, err := s.d.Guard.Check(body)
		if err != nil {
			var be *guard.BlockError
			if errors.As(err, &be) {
				s.d.Log.Warn("guard blocked request", "request_id", st.requestID, "key_id", st.key.ID, "reason", be.Reason, "score", res.InjectionScore)
				writeError(w, http.StatusBadRequest, "guard_blocked", "request blocked: "+be.Reason)
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
			return
		}
		if res.Redactions > 0 {
			s.d.Log.Info("guard redacted PII", "request_id", st.requestID, "key_id", st.key.ID, "redactions", res.Redactions)
		}
		st.body, st.info = body, info
		next.ServeHTTP(w, r)
	})
}

// parseInfo pulls the fields the middlewares need out of either request shape.
func parseInfo(body []byte) (reqInfo, error) {
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return reqInfo{}, errors.New("invalid JSON body")
	}
	if req.Model == "" {
		return reqInfo{}, errors.New("model is required")
	}
	info := reqInfo{Model: req.Model, Stream: req.Stream}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			var content any
			_ = json.Unmarshal(req.Messages[i].Content, &content)
			info.Prompt = contentText(content)
			break
		}
	}
	return info, nil
}

// contentText flattens string or text-part content; a copy of
// upstream.ContentText kept here so the server owns its parsing.
func contentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, p := range c {
			if part, ok := p.(map[string]any); ok {
				if t, ok := part["text"].(string); ok {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// rateLimit charges the key's buckets up front and reconciles afterwards (ADR-002).
func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateFrom(r.Context())
		lim := s.limitsFor(st.key)
		st.estTokens = ratelimit.EstimateTokens(st.body)
		dec, err := s.d.Limiter.Allow(r.Context(), st.key.ID, lim, st.estTokens)
		if err != nil {
			s.d.Log.Error("rate limiter failed closed", "err", err, "request_id", st.requestID)
			writeError(w, http.StatusServiceUnavailable, "api_error", "rate limiter unavailable")
			return
		}
		if !dec.Allowed {
			retry := int(math.Ceil(dec.RetryAfter.Seconds()))
			if retry < 1 {
				retry = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			writeError(w, http.StatusTooManyRequests, "rate_limit_error", fmt.Sprintf("%s per minute limit exceeded", dec.Limit))
			return
		}
		next.ServeHTTP(w, r)
		if st.usage.ok {
			actual := st.usage.input + st.usage.output
			if err := s.d.Limiter.Reconcile(r.Context(), st.key.ID, lim, st.estTokens, actual); err != nil {
				s.d.Log.Warn("token reconcile failed", "err", err, "request_id", st.requestID)
			}
		}
	})
}

func (s *Server) limitsFor(k auth.Key) ratelimit.Limits {
	lim := ratelimit.Limits{RPM: k.RPMLimit, TPM: k.TPMLimit}
	if lim.RPM <= 0 {
		lim.RPM = s.o.DefaultLimits.RPM
	}
	if lim.TPM <= 0 {
		lim.TPM = s.o.DefaultLimits.TPM
	}
	return lim
}

// idempotent replays stored responses for non-streaming requests (ADR-006).
func (s *Server) idempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateFrom(r.Context())
		idemKey := r.Header.Get(idempotency.Header)
		if idemKey == "" || s.d.Idempotency == nil {
			next.ServeHTTP(w, r)
			return
		}
		if st.info.Stream {
			s.d.Log.Warn("Idempotency-Key ignored for streaming request", "request_id", st.requestID)
			next.ServeHTTP(w, r)
			return
		}
		stored, found, err := s.d.Idempotency.Lookup(r.Context(), st.key.ID, idemKey)
		if err != nil {
			s.d.Log.Warn("idempotency lookup failed", "err", err, "request_id", st.requestID)
		}
		if found {
			for k, v := range stored.Headers {
				w.Header().Set(k, v)
			}
			w.Header().Set(idempotency.ReplayHeader, "true")
			st.provider = "replay"
			w.WriteHeader(stored.Status)
			_, _ = w.Write(stored.Body)
			// No upstream call: refund the token estimate (usage ok with zero tokens) and
			// still meter the request so replays are visible per key (ADR-006).
			st.usage = usage{ok: true}
			s.finish(st, stored.Status)
			return
		}
		rec := newRecorder(w, s.o.MaxBodyBytes)
		next.ServeHTTP(rec, r)
		if rec.status/100 != 2 || rec.overflow {
			return
		}
		saved := idempotency.Stored{Status: rec.status, Body: rec.buf, Headers: map[string]string{}}
		for _, h := range []string{"Content-Type", HeaderProvider, HeaderAttempts, HeaderUpstreamMs} {
			if v := rec.Header().Get(h); v != "" {
				saved.Headers[h] = v
			}
		}
		if err := s.d.Idempotency.Save(r.Context(), st.key.ID, idemKey, saved); err != nil {
			s.d.Log.Warn("idempotency save failed", "err", err, "request_id", st.requestID)
		}
	})
}

// cached serves and fills the semantic cache for opted-in, non-streaming
// requests (ADR-005). The opt-in header is the client's explicit ask, so
// temperature is not inspected.
func (s *Server) cached(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateFrom(r.Context())
		if !strings.EqualFold(r.Header.Get(cache.Header), "true") || st.info.Stream {
			next.ServeHTTP(w, r)
			return
		}
		if s.d.Cache == nil {
			metrics.CacheEvents.WithLabelValues(metrics.CacheDisabled).Inc()
			next.ServeHTTP(w, r)
			return
		}
		if st.info.Prompt == "" {
			next.ServeHTTP(w, r)
			return
		}
		body, hit, err := s.d.Cache.Lookup(r.Context(), st.info.Model, st.info.Prompt)
		if err != nil {
			s.d.Log.Warn("cache lookup failed", "err", err, "request_id", st.requestID)
		}
		if hit {
			st.provider = "cache"
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(cache.Header, "hit")
			w.Header().Set(HeaderProvider, "cache")
			w.Header().Set(HeaderUpstreamMs, "0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			// Served from cache: refund the token estimate and meter a zero-cost row (ADR-005).
			st.usage = usage{ok: true}
			s.finish(st, http.StatusOK)
			return
		}
		w.Header().Set(cache.Header, "miss")
		rec := newRecorder(w, s.o.MaxBodyBytes)
		next.ServeHTTP(rec, r)
		if rec.status/100 != 2 || rec.overflow || len(rec.buf) == 0 {
			return
		}
		if err := s.d.Cache.Store(r.Context(), st.info.Model, st.info.Prompt, rec.buf); err != nil {
			s.d.Log.Warn("cache store failed", "err", err, "request_id", st.requestID)
		}
	})
}
