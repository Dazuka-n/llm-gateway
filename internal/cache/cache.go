// Package cache is the semantic response cache (ADR-005): the last user
// message is embedded and looked up with a KNN search in Redis Stack.
package cache

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/krishnanagpal/llm-gateway/internal/ids"
	"github.com/krishnanagpal/llm-gateway/internal/metrics"
)

const (
	// IndexName is the RediSearch index over cache:* hashes.
	IndexName = "cache_idx"
	keyPrefix = "cache:"
	// Header is the opt-in request header (ADR-005).
	Header = "X-Gateway-Cache"
	// embedTimeout bounds one embedding call so a slow embedder cannot stall requests.
	embedTimeout = 5 * time.Second
	// maxEmbedResponse caps the embedding response body read.
	maxEmbedResponse = 4 << 20
)

// Embedder turns text into a vector (consumer-defined; HTTPEmbedder in production).
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// Cache looks up and stores completions by prompt similarity.
type Cache struct {
	rdb       *redis.Client
	emb       Embedder
	dim       int
	threshold float64
	ttl       time.Duration
	log       *slog.Logger
}

// New returns a Cache. threshold is the minimum cosine similarity for a hit.
func New(rdb *redis.Client, emb Embedder, dim int, threshold float64, ttl time.Duration, log *slog.Logger) *Cache {
	if log == nil {
		log = slog.Default()
	}
	return &Cache{rdb: rdb, emb: emb, dim: dim, threshold: threshold, ttl: ttl, log: log}
}

// Enabled implements the server's Cache interface; a constructed Cache is always on.
func (c *Cache) Enabled() bool { return true }

// EnsureIndex creates the HNSW index if it does not exist yet. The client must
// speak RESP2 (Protocol: 2) because the FT.SEARCH reply parser below expects
// the flat array form.
func (c *Cache) EnsureIndex(ctx context.Context) error {
	err := c.rdb.Do(ctx, "FT.CREATE", IndexName, "ON", "HASH", "PREFIX", "1", keyPrefix, "SCHEMA",
		"model", "TAG",
		"vec", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", strconv.Itoa(c.dim), "DISTANCE_METRIC", "COSINE",
	).Err()
	if err != nil && !strings.Contains(err.Error(), "Index already exists") {
		return fmt.Errorf("creating %s: %w", IndexName, err)
	}
	return nil
}

// Lookup returns the cached response for a prompt similar enough to prompt
// for the same model.
func (c *Cache) Lookup(ctx context.Context, model, prompt string) ([]byte, bool, error) {
	vec, err := c.emb.Embed(ctx, prompt)
	if err != nil {
		metrics.CacheEvents.WithLabelValues(metrics.CacheError).Inc()
		return nil, false, fmt.Errorf("embedding prompt: %w", err)
	}
	query := fmt.Sprintf("@model:{%s}=>[KNN 1 @vec $v AS score]", escapeTag(model))
	res, err := c.rdb.Do(ctx, "FT.SEARCH", IndexName, query,
		"PARAMS", "2", "v", vecBytes(vec), "SORTBY", "score", "RETURN", "2", "score", "resp", "DIALECT", "2").Result()
	if err != nil {
		metrics.CacheEvents.WithLabelValues(metrics.CacheError).Inc()
		return nil, false, fmt.Errorf("searching %s: %w", IndexName, err)
	}
	body, distance, ok := parseSearch(res)
	// RediSearch COSINE returns distance = 1 - cosine similarity.
	if !ok || 1-distance < c.threshold {
		metrics.CacheEvents.WithLabelValues(metrics.CacheMiss).Inc()
		return nil, false, nil
	}
	metrics.CacheEvents.WithLabelValues(metrics.CacheHit).Inc()
	return body, true, nil
}

// Store saves a completion for prompt.
func (c *Cache) Store(ctx context.Context, model, prompt string, resp []byte) error {
	vec, err := c.emb.Embed(ctx, prompt)
	if err != nil {
		metrics.CacheEvents.WithLabelValues(metrics.CacheError).Inc()
		return fmt.Errorf("embedding prompt: %w", err)
	}
	key := keyPrefix + ids.UUID()
	pipe := c.rdb.TxPipeline()
	pipe.HSet(ctx, key, "model", model, "vec", vecBytes(vec), "resp", resp)
	pipe.Expire(ctx, key, c.ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		metrics.CacheEvents.WithLabelValues(metrics.CacheError).Inc()
		return fmt.Errorf("storing cache entry: %w", err)
	}
	metrics.CacheEvents.WithLabelValues(metrics.CacheStore).Inc()
	return nil
}

// parseSearch reads the RESP2 FT.SEARCH reply: [count, key, [field, value, ...]].
func parseSearch(res any) (body []byte, distance float64, ok bool) {
	arr, isArr := res.([]any)
	if !isArr || len(arr) < 3 {
		return nil, 0, false
	}
	fields, _ := arr[2].([]any)
	var scoreStr, resp string
	for i := 0; i+1 < len(fields); i += 2 {
		name, _ := fields[i].(string)
		val, _ := fields[i+1].(string)
		switch name {
		case "score":
			scoreStr = val
		case "resp":
			resp = val
		}
	}
	d, err := strconv.ParseFloat(scoreStr, 64)
	if err != nil || resp == "" {
		return nil, 0, false
	}
	return []byte(resp), d, true
}

func vecBytes(v []float32) []byte {
	buf := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

var tagSpecial = regexp.MustCompile(`[^A-Za-z0-9_]`)

// escapeTag escapes RediSearch TAG query punctuation (e.g. "-" in model names).
func escapeTag(s string) string {
	return tagSpecial.ReplaceAllStringFunc(s, func(m string) string { return `\` + m })
}

// HTTPEmbedder calls an OpenAI-compatible /v1/embeddings endpoint.
type HTTPEmbedder struct {
	url, model, apiKey string
	client             *http.Client
}

// NewHTTPEmbedder returns an Embedder for url (the full embeddings URL).
func NewHTTPEmbedder(url, model, apiKey string) *HTTPEmbedder {
	return &HTTPEmbedder{url: url, model: model, apiKey: apiKey, client: &http.Client{Timeout: embedTimeout}}
}

// Embed implements Embedder.
func (e *HTTPEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	payload, _ := json.Marshal(map[string]any{"input": text, "model": e.model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling embedder: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("embedder returned status %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxEmbedResponse)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding embedding: %w", err)
	}
	if len(out.Data) == 0 || len(out.Data[0].Embedding) == 0 {
		return nil, errors.New("embedder returned no vector")
	}
	return out.Data[0].Embedding, nil
}
