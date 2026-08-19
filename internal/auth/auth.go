// Package auth resolves gateway API keys (`gw_...`) to key records. Keys are
// stored as sha256 hashes; lookups go through a short in-process cache.
package auth

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/krishnanagpal/llm-gateway/internal/ids"
)

const (
	// KeyPrefix marks gateway keys so they are recognisable in logs and leaks.
	KeyPrefix = "gw_"
	// keyRandomBytes is the entropy of a generated key.
	keyRandomBytes = 32
)

// Sentinel errors returned by Authenticate.
var (
	ErrInvalidKey = errors.New("invalid api key")
	ErrNotFound   = errors.New("api key not found")
	ErrDisabled   = errors.New("api key disabled")
)

// Key is an API key record from the api_keys table.
type Key struct {
	ID       string
	Name     string
	RPMLimit int
	TPMLimit int
	Disabled bool
}

// Store is what the Authenticator needs from storage (consumer-defined).
type Store interface {
	// KeyByHash returns the key whose key_hash matches, or ErrNotFound.
	KeyByHash(ctx context.Context, hash string) (Key, error)
}

// Hash returns the hex sha256 of a plaintext key, the stored form.
func Hash(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// Generate returns a new plaintext key.
func Generate() string { return KeyPrefix + ids.Hex(keyRandomBytes) }

// FromRequest extracts the client key from `Authorization: Bearer` or `x-api-key`.
func FromRequest(r *http.Request) (string, bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		if tok, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(tok), true
		}
		return "", false
	}
	if k := r.Header.Get("x-api-key"); k != "" {
		return k, true
	}
	return "", false
}

type cacheEntry struct {
	hash    string
	key     Key
	expires time.Time
}

// Authenticator validates keys with a TTL + LRU cache in front of the Store.
type Authenticator struct {
	store Store
	ttl   time.Duration
	size  int
	now   func() time.Time

	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List // front = most recently used
}

// New returns an Authenticator caching up to size keys for ttl.
func New(store Store, ttl time.Duration, size int) *Authenticator {
	if size < 1 {
		size = 1
	}
	return &Authenticator{store: store, ttl: ttl, size: size, now: time.Now, items: map[string]*list.Element{}, order: list.New()}
}

// Authenticate resolves a plaintext key. Disabled keys return ErrDisabled.
func (a *Authenticator) Authenticate(ctx context.Context, plaintext string) (Key, error) {
	if !strings.HasPrefix(plaintext, KeyPrefix) {
		return Key{}, ErrInvalidKey
	}
	hash := Hash(plaintext)
	key, ok := a.get(hash)
	if !ok {
		var err error
		key, err = a.store.KeyByHash(ctx, hash)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return Key{}, ErrNotFound
			}
			return Key{}, fmt.Errorf("looking up api key: %w", err)
		}
		a.put(hash, key)
	}
	if key.Disabled {
		return Key{}, ErrDisabled
	}
	return key, nil
}

func (a *Authenticator) get(hash string) (Key, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	el, ok := a.items[hash]
	if !ok {
		return Key{}, false
	}
	ent := el.Value.(*cacheEntry)
	if a.now().After(ent.expires) {
		a.order.Remove(el)
		delete(a.items, hash)
		return Key{}, false
	}
	a.order.MoveToFront(el)
	return ent.key, true
}

func (a *Authenticator) put(hash string, key Key) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if el, ok := a.items[hash]; ok {
		el.Value = &cacheEntry{hash: hash, key: key, expires: a.now().Add(a.ttl)}
		a.order.MoveToFront(el)
		return
	}
	a.items[hash] = a.order.PushFront(&cacheEntry{hash: hash, key: key, expires: a.now().Add(a.ttl)})
	for a.order.Len() > a.size {
		last := a.order.Back()
		delete(a.items, last.Value.(*cacheEntry).hash)
		a.order.Remove(last)
	}
}
