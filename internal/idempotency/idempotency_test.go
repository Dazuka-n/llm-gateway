package idempotency

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeStore struct {
	data map[string][]byte
	ttls map[string]time.Duration
}

func newFake() *fakeStore {
	return &fakeStore{data: map[string][]byte{}, ttls: map[string]time.Duration{}}
}

func (f *fakeStore) Get(_ context.Context, key string) ([]byte, error) {
	b, ok := f.data[key]
	if !ok {
		return nil, ErrNotFound
	}
	return b, nil
}

func (f *fakeStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	f.data[key] = value
	f.ttls[key] = ttl
	return nil
}

func TestSaveAndLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFake()
	h := New(fs, time.Hour, 1024)

	_, found, err := h.Lookup(ctx, "k1", "abc")
	require.NoError(t, err)
	require.False(t, found)

	want := Stored{Status: 200, Headers: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"ok":true}`)}
	require.NoError(t, h.Save(ctx, "k1", "abc", want))
	require.Equal(t, time.Hour, fs.ttls["idem:k1:abc"])

	got, found, err := h.Lookup(ctx, "k1", "abc")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, want, *got)

	_, found, err = h.Lookup(ctx, "k2", "abc")
	require.NoError(t, err)
	require.False(t, found, "keys are scoped per api key")
}

func TestSaveSkipsOversizedBody(t *testing.T) {
	t.Parallel()
	fs := newFake()
	h := New(fs, time.Hour, 4)
	require.NoError(t, h.Save(context.Background(), "k", "x", Stored{Status: 200, Body: []byte("12345")}))
	require.Empty(t, fs.data)
}

func TestLookupCorruptEntry(t *testing.T) {
	t.Parallel()
	fs := newFake()
	fs.data["idem:k:x"] = []byte("not json")
	_, _, err := New(fs, time.Hour, 10).Lookup(context.Background(), "k", "x")
	require.Error(t, err)
}
