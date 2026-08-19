package auth

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeStore struct {
	keys  map[string]Key
	calls int
}

func (f *fakeStore) KeyByHash(_ context.Context, hash string) (Key, error) {
	f.calls++
	k, ok := f.keys[hash]
	if !ok {
		return Key{}, ErrNotFound
	}
	return k, nil
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	good, disabled := Generate(), Generate()
	store := &fakeStore{keys: map[string]Key{
		Hash(good):     {ID: "k1", Name: "good", RPMLimit: 10, TPMLimit: 100},
		Hash(disabled): {ID: "k2", Disabled: true},
	}}
	now := time.Unix(0, 0)
	a := New(store, time.Minute, 10)
	a.now = func() time.Time { return now }
	ctx := context.Background()

	k, err := a.Authenticate(ctx, good)
	require.NoError(t, err)
	require.Equal(t, "k1", k.ID)
	_, err = a.Authenticate(ctx, good)
	require.NoError(t, err)
	require.Equal(t, 1, store.calls, "second lookup served from cache")

	now = now.Add(61 * time.Second)
	_, err = a.Authenticate(ctx, good)
	require.NoError(t, err)
	require.Equal(t, 2, store.calls, "expired entry goes back to the store")

	_, err = a.Authenticate(ctx, disabled)
	require.ErrorIs(t, err, ErrDisabled)
	_, err = a.Authenticate(ctx, Generate())
	require.ErrorIs(t, err, ErrNotFound)
	_, err = a.Authenticate(ctx, "sk-not-ours")
	require.ErrorIs(t, err, ErrInvalidKey)
}

func TestCacheEvictsLRU(t *testing.T) {
	t.Parallel()
	store := &fakeStore{keys: map[string]Key{}}
	keys := []string{Generate(), Generate(), Generate()}
	for i, k := range keys {
		store.keys[Hash(k)] = Key{ID: string(rune('a' + i))}
	}
	a := New(store, time.Minute, 2)
	ctx := context.Background()
	_, _ = a.Authenticate(ctx, keys[0])
	_, _ = a.Authenticate(ctx, keys[1])
	_, _ = a.Authenticate(ctx, keys[0]) // touch 0 so 1 is least recent
	_, _ = a.Authenticate(ctx, keys[2]) // evicts 1
	require.Equal(t, 3, store.calls)
	_, _ = a.Authenticate(ctx, keys[0])
	require.Equal(t, 3, store.calls, "0 still cached")
	_, _ = a.Authenticate(ctx, keys[1])
	require.Equal(t, 4, store.calls, "1 was evicted")
}

func TestFromRequest(t *testing.T) {
	t.Parallel()
	r, _ := http.NewRequest(http.MethodPost, "/", nil)
	_, ok := FromRequest(r)
	require.False(t, ok)

	r.Header.Set("x-api-key", "gw_x")
	tok, ok := FromRequest(r)
	require.True(t, ok)
	require.Equal(t, "gw_x", tok)

	r.Header.Set("Authorization", "Bearer gw_y")
	tok, ok = FromRequest(r)
	require.True(t, ok)
	require.Equal(t, "gw_y", tok)

	r.Header.Set("Authorization", "Basic abc")
	_, ok = FromRequest(r)
	require.False(t, ok)
}

func TestHashAndGenerate(t *testing.T) {
	t.Parallel()
	k := Generate()
	require.Len(t, k, len(KeyPrefix)+2*keyRandomBytes)
	require.Len(t, Hash(k), 64)
	require.NotEqual(t, Generate(), k)
}
