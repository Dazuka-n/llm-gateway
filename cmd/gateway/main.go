// Command gateway is the LLM gateway binary: it loads config, wires the
// packages together and serves until SIGTERM, draining in-flight streams and
// flushing the meter before exit.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	"github.com/krishnanagpal/llm-gateway/internal/auth"
	"github.com/krishnanagpal/llm-gateway/internal/breaker"
	"github.com/krishnanagpal/llm-gateway/internal/cache"
	"github.com/krishnanagpal/llm-gateway/internal/config"
	"github.com/krishnanagpal/llm-gateway/internal/guard"
	"github.com/krishnanagpal/llm-gateway/internal/idempotency"
	"github.com/krishnanagpal/llm-gateway/internal/meter"
	"github.com/krishnanagpal/llm-gateway/internal/ratelimit"
	"github.com/krishnanagpal/llm-gateway/internal/router"
	"github.com/krishnanagpal/llm-gateway/internal/server"
	"github.com/krishnanagpal/llm-gateway/internal/upstream"
)

const (
	readHeaderTimeout = 10 * time.Second
	startupTimeout    = 15 * time.Second
	maxIdleConns      = 256
)

func main() {
	if err := run(); err != nil {
		slog.Error("gateway exited", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	log := newLogger(cfg.LogLevel)
	slog.SetDefault(log)
	log.Info("starting gateway", "config", cfg.String())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	startCtx, cancelStart := context.WithTimeout(ctx, startupTimeout)
	defer cancelStart()

	// Redis (RESP2 so the semantic cache can parse FT.SEARCH replies).
	ropt, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return fmt.Errorf("parsing REDIS_URL: %w", err)
	}
	ropt.Protocol = 2
	rdb := redis.NewClient(ropt)
	defer rdb.Close()
	if err := rdb.Ping(startCtx).Err(); err != nil {
		return fmt.Errorf("pinging redis: %w", err)
	}

	pool, err := pgxpool.New(startCtx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connecting to postgres: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(startCtx); err != nil {
		return fmt.Errorf("pinging postgres: %w", err)
	}

	// Upstreams, breakers, router (ADR-003, ADR-006).
	httpClient := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          maxIdleConns,
		MaxIdleConnsPerHost:   maxIdleConns,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: cfg.UpstreamTimeout, // per attempt; no total timeout so streams live
	}}
	retry := upstream.RetryPolicy{MaxAttempts: cfg.RetryMaxAttempts, BaseBackoff: cfg.RetryBaseBackoff, MaxBackoff: cfg.RetryMaxBackoff}
	providers := map[string]router.Provider{}
	breakers := map[string]router.Breaker{}
	for name, p := range cfg.Providers {
		if p.BaseURL == "" {
			continue
		}
		providers[name] = upstream.New(upstream.Config{Name: name, Shape: upstream.Shape(p.Shape), BaseURL: p.BaseURL, APIKey: p.APIKey, Retry: retry}, httpClient, log)
		breakers[name] = breaker.New(cfg.BreakerFailureThreshold, cfg.BreakerOpenDuration)
	}
	rt, err := router.New(cfg.ModelRoutes, providers, breakers, log)
	if err != nil {
		return fmt.Errorf("building router: %w", err)
	}

	g, err := guard.New(guard.Config{PIIMode: guard.Mode(cfg.GuardPIIMode), InjectionMode: guard.Mode(cfg.GuardInjectionMode), InjectionThreshold: cfg.GuardInjectionThreshold})
	if err != nil {
		return fmt.Errorf("building guard: %w", err)
	}
	prices, err := meter.ParsePrices(cfg.PricesJSON)
	if err != nil {
		return err
	}

	keyStore := auth.NewPgStore(pool)
	sink := meter.NewPgSink(pool)
	mtr := meter.New(sink, cfg.MeterFlushInterval, cfg.MeterBatchSize, cfg.MeterBuffer, log)

	deps := server.Deps{
		Auth:        auth.New(keyStore, cfg.AuthCacheTTL, cfg.AuthCacheSize),
		Limiter:     ratelimit.New(rdb, cfg.RateLimitFailOpen, log),
		Guard:       g,
		Idempotency: idempotency.New(idempotency.NewRedisStore(rdb), cfg.IdempotencyTTL, cfg.IdempotencyMaxBodyBytes),
		Router:      rt,
		Meter:       mtr,
		Keys:        keyStore,
		Usage:       sink,
		Prices:      prices,
		Log:         log,
		Ready: map[string]server.Pinger{
			"redis":    func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
			"postgres": pool.Ping,
		},
	}
	if cfg.CacheEnabled() { // ADR-005: no embedding endpoint means no cache
		c := cache.New(rdb, cache.NewHTTPEmbedder(cfg.EmbeddingURL, cfg.EmbeddingModel, cfg.EmbeddingAPIKey), cfg.EmbeddingDim, cfg.CacheSimilarityThreshold, cfg.CacheTTL, log)
		if err := c.EnsureIndex(startCtx); err != nil {
			return err
		}
		deps.Cache = c
	} else {
		log.Info("semantic cache disabled: EMBEDDING_URL is empty")
	}

	srv := server.New(deps, server.Options{
		AdminToken:    cfg.AdminToken,
		MaxBodyBytes:  cfg.MaxBodyBytes,
		DefaultLimits: ratelimit.Limits{RPM: cfg.RateLimitDefaultRPM, TPM: cfg.RateLimitDefaultTPM},
	})
	httpSrv := &http.Server{Addr: cfg.ListenAddr, Handler: srv.Handler(), ReadHeaderTimeout: readHeaderTimeout}

	meterCtx, stopMeter := context.WithCancel(context.Background())
	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		mtr.Run(meterCtx)
		return nil
	})
	eg.Go(func() error {
		log.Info("listening", "addr", cfg.ListenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	})
	eg.Go(func() error {
		<-egCtx.Done()
		log.Info("shutting down", "timeout", cfg.ShutdownTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		// Shutdown waits for in-flight requests (including streams) up to the timeout.
		err := httpSrv.Shutdown(shutdownCtx)
		stopMeter() // handlers have returned, so every meter.Record has been issued
		return err
	})
	return eg.Wait()
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}
