package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/krishnanagpal/llm-gateway/internal/meter"
	"github.com/krishnanagpal/llm-gateway/internal/metrics"
	"github.com/krishnanagpal/llm-gateway/internal/router"
	"github.com/krishnanagpal/llm-gateway/internal/stream"
	"github.com/krishnanagpal/llm-gateway/internal/upstream"
)

// upstreamHeaders are copied from the provider response to the client.
var upstreamHeaders = []string{"Content-Type", "anthropic-ratelimit-requests-remaining", "x-ratelimit-remaining-requests"}

// usageParser is a UsageParser that can also read a non-streaming body.
type usageParser interface {
	stream.UsageParser
	ParseBody(body []byte) (int, int, bool)
}

func parserFor(shape upstream.Shape) usageParser {
	if shape == upstream.ShapeAnthropic {
		return stream.NewAnthropicParser()
	}
	return stream.NewOpenAIParser()
}

// handleChat proxies one request of the given client shape through the router.
func (s *Server) handleChat(shape upstream.Shape) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		st := stateFrom(ctx)
		req := upstream.Request{Shape: shape, Model: st.info.Model, Body: st.body, Stream: st.info.Stream}

		upstreamStart := time.Now()
		res, err := s.d.Router.Route(ctx, req)
		st.upstream = time.Since(upstreamStart)
		if err != nil {
			s.routeError(w, r, err)
			return
		}
		defer res.Resp.Body.Close()
		st.provider, st.attempts = res.Provider, res.Attempts

		h := w.Header()
		h.Set(HeaderProvider, res.Provider)
		h.Set(HeaderAttempts, strconv.Itoa(res.Attempts))
		h.Set(HeaderUpstreamMs, strconv.FormatInt(st.upstream.Milliseconds(), 10))
		for _, name := range upstreamHeaders {
			if v := res.Resp.Header.Get(name); v != "" {
				h.Set(name, v)
			}
		}

		if res.Resp.StatusCode/100 != 2 {
			// Client-caused upstream errors (400/401/404...) pass through untouched.
			w.WriteHeader(res.Resp.StatusCode)
			_, _ = io.Copy(w, res.Resp.Body)
			s.finish(st, res.Resp.StatusCode)
			return
		}

		parser := parserFor(res.Shape)
		if st.info.Stream {
			h.Set("Cache-Control", "no-cache")
			h.Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			// ADR-004: byte-exact passthrough; the client's context cancels the upstream on disconnect.
			if _, err := stream.Copy(ctx, w, res.Resp.Body, parser); err != nil {
				s.d.Log.Warn("stream ended early", "err", err, "request_id", st.requestID, "provider", res.Provider)
			}
			st.upstream = time.Since(upstreamStart)
			in, out, ok := parser.Usage()
			st.usage = usage{input: in, output: out, ok: ok}
			s.finish(st, http.StatusOK)
			return
		}

		body, err := io.ReadAll(io.LimitReader(res.Resp.Body, s.o.MaxBodyBytes))
		st.upstream = time.Since(upstreamStart)
		if err != nil {
			writeError(w, http.StatusBadGateway, "api_error", "reading upstream response")
			s.finish(st, http.StatusBadGateway)
			return
		}
		in, out, ok := parser.ParseBody(body)
		st.usage = usage{input: in, output: out, ok: ok}
		if res.Shape != shape {
			if body, err = upstream.TranslateResponse(body, res.Shape, shape); err != nil {
				writeError(w, http.StatusBadGateway, "api_error", "translating upstream response")
				s.finish(st, http.StatusBadGateway)
				return
			}
			h.Set("Content-Type", "application/json")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		s.finish(st, http.StatusOK)
	}
}

func (s *Server) routeError(w http.ResponseWriter, r *http.Request, err error) {
	st := stateFrom(r.Context())
	switch {
	case errors.Is(err, router.ErrNoRoute):
		writeError(w, http.StatusNotFound, "not_found_error", "no route for model "+st.info.Model)
		s.finish(st, http.StatusNotFound)
	case errors.Is(err, router.ErrAllFailed):
		s.d.Log.Error("all providers failed", "err", err, "request_id", st.requestID, "model", st.info.Model)
		writeError(w, http.StatusBadGateway, "api_error", "all upstream providers failed")
		s.finish(st, http.StatusBadGateway)
	case r.Context().Err() != nil:
		// Client went away; nothing to write.
		s.finish(st, 499)
	default:
		s.d.Log.Error("routing failed", "err", err, "request_id", st.requestID)
		writeError(w, http.StatusBadGateway, "api_error", "upstream request failed")
		s.finish(st, http.StatusBadGateway)
	}
}

// finish records the meter event and token/cost metrics for one request.
// When the upstream never reported usage the request estimate is kept and
// flagged estimated=true (ADR-004).
func (s *Server) finish(st *state, status int) {
	in, out, estimated := st.usage.input, st.usage.output, !st.usage.ok
	if estimated && in == 0 {
		in = st.estTokens
	}
	provider := st.provider
	if provider == "" {
		provider = "none"
	}
	cost := s.d.Prices.Cost(st.info.Model, in, out)
	if in > 0 || out > 0 {
		metrics.Tokens.WithLabelValues(st.key.ID, provider, st.info.Model, metrics.DirectionInput).Add(float64(in))
		metrics.Tokens.WithLabelValues(st.key.ID, provider, st.info.Model, metrics.DirectionOutput).Add(float64(out))
		metrics.Cost.WithLabelValues(st.key.ID, provider, st.info.Model).Add(cost)
	}
	s.d.Meter.Record(meter.Event{
		TS:           st.start,
		KeyID:        st.key.ID,
		Provider:     provider,
		Model:        st.info.Model,
		InputTokens:  in,
		OutputTokens: out,
		Estimated:    estimated,
		CostUSD:      cost,
		LatencyMS:    time.Since(st.start).Milliseconds(),
		Status:       status,
		RequestID:    st.requestID,
	})
}
