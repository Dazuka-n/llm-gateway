// Package idempotency stores finished non-streaming responses under the
// client's Idempotency-Key so a retry returns the original answer (ADR-006).
package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Header is the request header clients send.
const Header = "Idempotency-Key"

// ReplayHeader is set on responses served from the store.
const ReplayHeader = "X-Gateway-Idempotent-Replay"

// ErrNotFound is returned by Store.Get when the key has no entry.
var ErrNotFound = errors.New("idempotency key not found")

// Store is the key/value backend the Handler needs (consumer-defined).
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Stored is a captured response.
type Stored struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

// Handler encodes responses into a Store.
type Handler struct {
	store   Store
	ttl     time.Duration
	maxBody int64
}

// New returns a Handler storing responses for ttl; bodies larger than maxBody
// are not stored (ADR-006).
func New(store Store, ttl time.Duration, maxBody int64) *Handler {
	return &Handler{store: store, ttl: ttl, maxBody: maxBody}
}

func storageKey(keyID, idemKey string) string { return "idem:" + keyID + ":" + idemKey }

// Lookup returns the stored response for (keyID, idemKey) if any.
func (h *Handler) Lookup(ctx context.Context, keyID, idemKey string) (*Stored, bool, error) {
	raw, err := h.store.Get(ctx, storageKey(keyID, idemKey))
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("idempotency lookup: %w", err)
	}
	var s Stored
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false, fmt.Errorf("decoding stored response: %w", err)
	}
	return &s, true, nil
}

// Save stores a finished response. Oversized bodies are skipped, not an error.
func (h *Handler) Save(ctx context.Context, keyID, idemKey string, s Stored) error {
	if int64(len(s.Body)) > h.maxBody {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encoding response: %w", err)
	}
	if err := h.store.Set(ctx, storageKey(keyID, idemKey), raw, h.ttl); err != nil {
		return fmt.Errorf("idempotency save: %w", err)
	}
	return nil
}

// RedisStore implements Store on Redis.
type RedisStore struct{ rdb redis.Cmdable }

// NewRedisStore wraps a client.
func NewRedisStore(rdb redis.Cmdable) *RedisStore { return &RedisStore{rdb: rdb} }

// Get implements Store.
func (s *RedisStore) Get(ctx context.Context, key string) ([]byte, error) {
	b, err := s.rdb.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	return b, err
}

// Set implements Store.
func (s *RedisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.rdb.Set(ctx, key, value, ttl).Err()
}
