// Package upstream talks to LLM providers (Anthropic, OpenAI, vLLM) behind one
// client type, with per-attempt retries (ADR-006) and request shape translation.
package upstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

// Shape is the wire format a request or provider speaks.
type Shape string

const (
	// ShapeAnthropic is the Messages API (`POST /v1/messages`).
	ShapeAnthropic Shape = "anthropic"
	// ShapeOpenAI is Chat Completions (`POST /v1/chat/completions`), also spoken by vLLM.
	ShapeOpenAI Shape = "openai"

	anthropicVersion = "2023-06-01"
	drainLimit       = 64 << 10
)

// Path returns the request path for the shape.
func (s Shape) Path() string {
	if s == ShapeAnthropic {
		return "/v1/messages"
	}
	return "/v1/chat/completions"
}

// ErrUnavailable is returned when every attempt against a provider failed with
// a retryable status or connection error. The router falls back on it (ADR-003).
var ErrUnavailable = errors.New("upstream unavailable")

// Request is a client request ready to be forwarded.
type Request struct {
	Shape  Shape
	Model  string
	Body   []byte
	Stream bool
}

// Config describes one provider.
type Config struct {
	Name    string
	Shape   Shape
	BaseURL string
	APIKey  string
	Retry   RetryPolicy
}

// Provider sends requests to one upstream with retries.
type Provider struct {
	cfg    Config
	client *http.Client
	log    *slog.Logger
	rnd    func() float64
	sleep  func(context.Context, time.Duration) error
}

// New builds a Provider. client should have a ResponseHeaderTimeout rather than
// a total Timeout so streams are not cut off.
func New(cfg Config, client *http.Client, log *slog.Logger) *Provider {
	if client == nil {
		client = http.DefaultClient
	}
	if log == nil {
		log = slog.Default()
	}
	if cfg.Retry.MaxAttempts < 1 {
		cfg.Retry.MaxAttempts = 1
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Provider{cfg: cfg, client: client, log: log, rnd: rand.Float64, sleep: sleepCtx}
}

// Name returns the provider name used in routes and metrics.
func (p *Provider) Name() string { return p.cfg.Name }

// Shape returns the wire format the provider speaks.
func (p *Provider) Shape() Shape { return p.cfg.Shape }

// Do forwards req, translating the body if the shapes differ, and retries on
// 429/5xx/529/connection errors with exponential backoff and full jitter.
// It returns the number of attempts made. A non-retryable response (2xx or
// client 4xx) is returned to the caller unchanged; when attempts are
// exhausted it returns an error wrapping ErrUnavailable.
func (p *Provider) Do(ctx context.Context, req Request) (*http.Response, int, error) {
	body, err := Prepare(req, p.cfg.Shape)
	if err != nil {
		return nil, 0, fmt.Errorf("preparing request for %s: %w", p.cfg.Name, err)
	}
	var lastErr error
	attempts := 0
	for attempt := 0; attempt < p.cfg.Retry.MaxAttempts; attempt++ {
		if attempt > 0 {
			d := Backoff(attempt-1, p.cfg.Retry.BaseBackoff, p.cfg.Retry.MaxBackoff, p.rnd())
			if err := p.sleep(ctx, d); err != nil {
				return nil, attempts, fmt.Errorf("%s: %w", p.cfg.Name, err)
			}
		}
		attempts++
		resp, err := p.send(ctx, body)
		if err != nil {
			if ctx.Err() != nil {
				return nil, attempts, fmt.Errorf("%s: %w", p.cfg.Name, ctx.Err())
			}
			lastErr = err
			p.log.Warn("upstream connection error", "provider", p.cfg.Name, "attempt", attempts, "err", err)
			continue
		}
		if !Retryable(resp.StatusCode) {
			return resp, attempts, nil
		}
		lastErr = fmt.Errorf("status %d", resp.StatusCode)
		p.log.Warn("upstream retryable status", "provider", p.cfg.Name, "attempt", attempts, "status", resp.StatusCode)
		drain(resp)
	}
	return nil, attempts, fmt.Errorf("%s after %d attempts (%v): %w", p.cfg.Name, attempts, lastErr, ErrUnavailable)
}

func (p *Provider) send(ctx context.Context, body []byte) (*http.Response, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+p.cfg.Shape.Path(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	switch p.cfg.Shape {
	case ShapeAnthropic:
		hreq.Header.Set("x-api-key", p.cfg.APIKey)
		hreq.Header.Set("anthropic-version", anthropicVersion)
	default:
		if p.cfg.APIKey != "" {
			hreq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
		}
	}
	return p.client.Do(hreq)
}

// Prepare returns the body to send to a provider of shape target: translated
// when the shapes differ (see Translate) and, for OpenAI-shaped streams, with
// stream_options.include_usage injected so a usage chunk arrives (ADR-004).
func Prepare(req Request, target Shape) ([]byte, error) {
	body := req.Body
	if req.Shape != target {
		var err error
		if body, err = Translate(body, req.Shape, target); err != nil {
			return nil, err
		}
	}
	if target == ShapeOpenAI && req.Stream {
		return InjectIncludeUsage(body)
	}
	return body, nil
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
	_ = resp.Body.Close()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
