// Package config loads the gateway configuration from environment variables,
// applies defaults and validates it so the process fails fast at startup.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Provider names accepted in MODEL_ROUTES.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	ProviderVLLM      = "vllm"
)

// Shape strings for providers; mirrored by upstream.Shape without importing it.
const (
	ShapeAnthropic = "anthropic"
	ShapeOpenAI    = "openai"
)

const redacted = "[redacted]"

// Provider is one upstream endpoint.
type Provider struct {
	Name    string
	Shape   string
	BaseURL string
	APIKey  string
}

// Config is the whole gateway configuration.
type Config struct {
	ListenAddr   string
	LogLevel     string
	RedisURL     string
	DatabaseURL  string
	AdminToken   string
	MaxBodyBytes int64

	ModelRoutes map[string][]string
	Providers   map[string]Provider

	UpstreamTimeout  time.Duration
	RetryMaxAttempts int
	RetryBaseBackoff time.Duration
	RetryMaxBackoff  time.Duration

	BreakerFailureThreshold int
	BreakerOpenDuration     time.Duration

	RateLimitFailOpen   bool
	RateLimitDefaultRPM int
	RateLimitDefaultTPM int

	AuthCacheTTL  time.Duration
	AuthCacheSize int

	IdempotencyTTL          time.Duration
	IdempotencyMaxBodyBytes int64

	EmbeddingURL             string
	EmbeddingModel           string
	EmbeddingAPIKey          string
	EmbeddingDim             int
	CacheSimilarityThreshold float64
	CacheTTL                 time.Duration

	GuardPIIMode            string
	GuardInjectionMode      string
	GuardInjectionThreshold float64

	PricesJSON string

	MeterFlushInterval time.Duration
	MeterBatchSize     int
	MeterBuffer        int

	ShutdownTimeout time.Duration
}

// Load reads the configuration from the process environment.
func Load() (*Config, error) { return LoadFrom(os.LookupEnv) }

// LoadFrom reads the configuration via lookup (os.LookupEnv in production).
func LoadFrom(lookup func(string) (string, bool)) (*Config, error) {
	e := &env{lookup: lookup}
	c := &Config{
		ListenAddr:   e.str("LISTEN_ADDR", ":8080"),
		LogLevel:     e.str("LOG_LEVEL", "info"),
		RedisURL:     e.str("REDIS_URL", "redis://localhost:6379/0"),
		DatabaseURL:  e.str("DATABASE_URL", "postgres://gateway:gateway@localhost:5432/gateway?sslmode=disable"),
		AdminToken:   e.str("ADMIN_TOKEN", ""),
		MaxBodyBytes: e.int64("MAX_BODY_BYTES", 4<<20),

		UpstreamTimeout:  e.dur("UPSTREAM_TIMEOUT", 120*time.Second),
		RetryMaxAttempts: e.int("RETRY_MAX_ATTEMPTS", 3),
		RetryBaseBackoff: e.dur("RETRY_BASE_BACKOFF", 200*time.Millisecond),
		RetryMaxBackoff:  e.dur("RETRY_MAX_BACKOFF", 5*time.Second),

		BreakerFailureThreshold: e.int("BREAKER_FAILURE_THRESHOLD", 5),
		BreakerOpenDuration:     e.dur("BREAKER_OPEN_DURATION", 30*time.Second),

		RateLimitFailOpen:   e.boolean("RATELIMIT_FAIL_OPEN", true),
		RateLimitDefaultRPM: e.int("RATELIMIT_DEFAULT_RPM", 60),
		RateLimitDefaultTPM: e.int("RATELIMIT_DEFAULT_TPM", 100_000),

		AuthCacheTTL:  e.dur("AUTH_CACHE_TTL", 60*time.Second),
		AuthCacheSize: e.int("AUTH_CACHE_SIZE", 10_000),

		IdempotencyTTL:          e.dur("IDEMPOTENCY_TTL", 24*time.Hour),
		IdempotencyMaxBodyBytes: e.int64("IDEMPOTENCY_MAX_BODY_BYTES", 1<<20),

		EmbeddingURL:             e.str("EMBEDDING_URL", ""),
		EmbeddingModel:           e.str("EMBEDDING_MODEL", "text-embedding-3-small"),
		EmbeddingAPIKey:          e.str("EMBEDDING_API_KEY", ""),
		EmbeddingDim:             e.int("EMBEDDING_DIM", 1536),
		CacheSimilarityThreshold: e.float("CACHE_SIMILARITY_THRESHOLD", 0.95),
		CacheTTL:                 e.dur("CACHE_TTL", time.Hour),

		GuardPIIMode:            e.str("GUARD_PII_MODE", "redact"),
		GuardInjectionMode:      e.str("GUARD_INJECTION_MODE", "block"),
		GuardInjectionThreshold: e.float("GUARD_INJECTION_THRESHOLD", 0.7),

		PricesJSON: e.str("PRICES_JSON", ""),

		MeterFlushInterval: e.dur("METER_FLUSH_INTERVAL", 500*time.Millisecond),
		MeterBatchSize:     e.int("METER_BATCH_SIZE", 100),
		MeterBuffer:        e.int("METER_BUFFER", 10_000),

		ShutdownTimeout: e.dur("SHUTDOWN_TIMEOUT", 30*time.Second),
	}
	routes := e.str("MODEL_ROUTES", `{"claude-sonnet-5-5":["anthropic"],"gpt-4o-mini":["openai"]}`)
	if err := json.Unmarshal([]byte(routes), &c.ModelRoutes); err != nil {
		e.errs = append(e.errs, fmt.Errorf("MODEL_ROUTES: %w", err))
	}
	c.Providers = map[string]Provider{
		ProviderAnthropic: {Name: ProviderAnthropic, Shape: ShapeAnthropic, BaseURL: e.str("ANTHROPIC_BASE_URL", "https://api.anthropic.com"), APIKey: e.str("ANTHROPIC_API_KEY", "")},
		ProviderOpenAI:    {Name: ProviderOpenAI, Shape: ShapeOpenAI, BaseURL: e.str("OPENAI_BASE_URL", "https://api.openai.com"), APIKey: e.str("OPENAI_API_KEY", "")},
		ProviderVLLM:      {Name: ProviderVLLM, Shape: ShapeOpenAI, BaseURL: e.str("VLLM_BASE_URL", ""), APIKey: e.str("VLLM_API_KEY", "")},
	}
	if len(e.errs) > 0 {
		return nil, errors.Join(e.errs...)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate checks cross-field constraints.
func (c *Config) Validate() error {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.AdminToken == "" {
		fail("ADMIN_TOKEN is required")
	}
	if _, err := url.Parse(c.RedisURL); err != nil || !strings.HasPrefix(c.RedisURL, "redis") {
		fail("REDIS_URL must be a redis:// or rediss:// URL")
	}
	if c.DatabaseURL == "" {
		fail("DATABASE_URL is required")
	}
	if len(c.ModelRoutes) == 0 {
		fail("MODEL_ROUTES must map at least one model")
	}
	used := map[string]bool{}
	for model, providers := range c.ModelRoutes {
		if len(providers) == 0 {
			fail("MODEL_ROUTES[%q] has no providers", model)
		}
		for _, p := range providers {
			if _, ok := c.Providers[p]; !ok {
				fail("MODEL_ROUTES[%q]: unknown provider %q", model, p)
			}
			used[p] = true
		}
	}
	for name := range used {
		p := c.Providers[name]
		if p.BaseURL == "" {
			fail("provider %s is routed but has no base URL", name)
		} else if u, err := url.Parse(p.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
			fail("provider %s: invalid base URL %q", name, p.BaseURL)
		}
		if name != ProviderVLLM && p.APIKey == "" {
			fail("provider %s is routed but has no API key", name)
		}
	}
	if c.RetryMaxAttempts < 1 {
		fail("RETRY_MAX_ATTEMPTS must be >= 1")
	}
	if c.RetryBaseBackoff < 0 || c.RetryMaxBackoff < c.RetryBaseBackoff {
		fail("RETRY_MAX_BACKOFF must be >= RETRY_BASE_BACKOFF >= 0")
	}
	if c.BreakerFailureThreshold < 1 {
		fail("BREAKER_FAILURE_THRESHOLD must be >= 1")
	}
	if c.RateLimitDefaultRPM < 1 || c.RateLimitDefaultTPM < 1 {
		fail("RATELIMIT_DEFAULT_RPM and RATELIMIT_DEFAULT_TPM must be >= 1")
	}
	if c.CacheSimilarityThreshold <= 0 || c.CacheSimilarityThreshold > 1 {
		fail("CACHE_SIMILARITY_THRESHOLD must be in (0,1]")
	}
	if c.EmbeddingURL != "" && c.EmbeddingDim < 1 {
		fail("EMBEDDING_DIM must be >= 1")
	}
	switch c.GuardPIIMode {
	case "off", "redact", "block":
	default:
		fail("GUARD_PII_MODE must be off|redact|block")
	}
	switch c.GuardInjectionMode {
	case "off", "block":
	default:
		fail("GUARD_INJECTION_MODE must be off|block")
	}
	if c.GuardInjectionThreshold <= 0 || c.GuardInjectionThreshold > 1 {
		fail("GUARD_INJECTION_THRESHOLD must be in (0,1]")
	}
	if c.PricesJSON != "" {
		var probe map[string]struct{ Input, Output float64 }
		if err := json.Unmarshal([]byte(c.PricesJSON), &probe); err != nil {
			fail("PRICES_JSON: %v", err)
		}
	}
	if c.MeterBatchSize < 1 || c.MeterFlushInterval <= 0 || c.MeterBuffer < 1 {
		fail("METER_BATCH_SIZE, METER_BUFFER must be >= 1 and METER_FLUSH_INTERVAL > 0")
	}
	if c.MaxBodyBytes < 1 {
		fail("MAX_BODY_BYTES must be >= 1")
	}
	return errors.Join(errs...)
}

// CacheEnabled reports whether the semantic cache is configured (ADR-005).
func (c *Config) CacheEnabled() bool { return c.EmbeddingURL != "" }

// String renders the config for the startup log with secrets redacted.
func (c *Config) String() string {
	cp := *c
	cp.AdminToken = redacted
	cp.EmbeddingAPIKey = mask(cp.EmbeddingAPIKey)
	cp.RedisURL = redactURL(cp.RedisURL)
	cp.DatabaseURL = redactURL(cp.DatabaseURL)
	cp.Providers = map[string]Provider{}
	for k, p := range c.Providers {
		p.APIKey = mask(p.APIKey)
		cp.Providers[k] = p
	}
	b, _ := json.Marshal(cp)
	return string(b)
}

func mask(s string) string {
	if s == "" {
		return ""
	}
	return redacted
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return redacted
	}
	if u.User != nil {
		u.User = url.UserPassword(u.User.Username(), "xxx")
	}
	return u.String()
}

// env collects parse errors instead of failing on the first one.
type env struct {
	lookup func(string) (string, bool)
	errs   []error
}

func (e *env) str(name, def string) string {
	if v, ok := e.lookup(name); ok && v != "" {
		return v
	}
	return def
}

func (e *env) int(name string, def int) int {
	v, ok := e.lookup(name)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s: %w", name, err))
	}
	return n
}

func (e *env) int64(name string, def int64) int64 {
	v, ok := e.lookup(name)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s: %w", name, err))
	}
	return n
}

func (e *env) float(name string, def float64) float64 {
	v, ok := e.lookup(name)
	if !ok || v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s: %w", name, err))
	}
	return f
}

func (e *env) boolean(name string, def bool) bool {
	v, ok := e.lookup(name)
	if !ok || v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s: %w", name, err))
	}
	return b
}

func (e *env) dur(name string, def time.Duration) time.Duration {
	v, ok := e.lookup(name)
	if !ok || v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		e.errs = append(e.errs, fmt.Errorf("%s: %w", name, err))
	}
	return d
}
