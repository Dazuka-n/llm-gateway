package router

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/krishnanagpal/llm-gateway/internal/breaker"
	"github.com/krishnanagpal/llm-gateway/internal/upstream"
)

type fakeProvider struct {
	name  string
	shape upstream.Shape
	err   error
	calls int
}

func (f *fakeProvider) Name() string          { return f.name }
func (f *fakeProvider) Shape() upstream.Shape { return f.shape }
func (f *fakeProvider) Do(context.Context, upstream.Request) (*http.Response, int, error) {
	f.calls++
	if f.err != nil {
		return nil, 3, f.err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, 1, nil
}

func unavailable(name string) error {
	return errors.Join(errors.New(name+" down"), upstream.ErrUnavailable)
}

func build(t *testing.T, routes map[string][]string, provs ...*fakeProvider) (*Router, map[string]*breaker.Breaker, map[string]*fakeProvider) {
	t.Helper()
	providers := map[string]Provider{}
	breakers := map[string]Breaker{}
	bs := map[string]*breaker.Breaker{}
	ps := map[string]*fakeProvider{}
	for _, p := range provs {
		providers[p.name] = p
		b := breaker.New(2, time.Hour)
		bs[p.name], breakers[p.name], ps[p.name] = b, b, p
	}
	r, err := New(routes, providers, breakers, nil)
	require.NoError(t, err)
	return r, bs, ps
}

func TestRouteFallbackOrdering(t *testing.T) {
	t.Parallel()
	routes := map[string][]string{"m": {"a", "b", "c"}}
	ctx := context.Background()

	t.Run("first healthy provider wins", func(t *testing.T) {
		t.Parallel()
		r, _, ps := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI})
		res, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
		require.NoError(t, err)
		require.Equal(t, "a", res.Provider)
		require.Equal(t, 1, res.Attempts)
		require.Zero(t, ps["b"].calls)
	})

	t.Run("falls back past exhausted provider and trips breaker", func(t *testing.T) {
		t.Parallel()
		r, bs, _ := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeOpenAI, err: unavailable("a")},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI})
		res, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
		require.NoError(t, err)
		require.Equal(t, "b", res.Provider)
		require.Equal(t, 4, res.Attempts, "3 failed attempts on a + 1 on b")
		require.Equal(t, breaker.Closed, bs["a"].State(), "one failure below threshold")
		_, err = r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
		require.NoError(t, err)
		require.Equal(t, breaker.Open, bs["a"].State(), "second consecutive failure opens")
	})

	t.Run("open breaker is skipped without calling provider", func(t *testing.T) {
		t.Parallel()
		r, bs, ps := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI})
		bs["a"].Failure()
		bs["a"].Failure()
		require.Equal(t, breaker.Open, bs["a"].State())
		res, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
		require.NoError(t, err)
		require.Equal(t, "b", res.Provider)
		require.Zero(t, ps["a"].calls)
	})

	t.Run("all failed", func(t *testing.T) {
		t.Parallel()
		r, _, _ := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeOpenAI, err: unavailable("a")},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI, err: unavailable("b")},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI, err: unavailable("c")})
		_, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
		require.ErrorIs(t, err, ErrAllFailed)
		require.ErrorIs(t, err, upstream.ErrUnavailable)
	})

	t.Run("non-upstream error does not trip breaker but still falls back", func(t *testing.T) {
		t.Parallel()
		r, bs, _ := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeOpenAI, err: errors.New("bad translation")},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI})
		for i := 0; i < 3; i++ {
			res, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI})
			require.NoError(t, err)
			require.Equal(t, "b", res.Provider)
		}
		require.Equal(t, breaker.Closed, bs["a"].State())
	})

	t.Run("streaming skips cross-shape providers", func(t *testing.T) {
		t.Parallel()
		r, _, ps := build(t, routes,
			&fakeProvider{name: "a", shape: upstream.ShapeAnthropic},
			&fakeProvider{name: "b", shape: upstream.ShapeOpenAI},
			&fakeProvider{name: "c", shape: upstream.ShapeOpenAI})
		res, err := r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI, Stream: true})
		require.NoError(t, err)
		require.Equal(t, "b", res.Provider)
		require.Zero(t, ps["a"].calls)
		res, err = r.Route(ctx, upstream.Request{Model: "m", Shape: upstream.ShapeOpenAI, Stream: false})
		require.NoError(t, err)
		require.Equal(t, "a", res.Provider, "non-streaming cross-shape is translated, not skipped")
	})
}

func TestRouteNoRouteAndDefault(t *testing.T) {
	t.Parallel()
	r, _, _ := build(t, map[string][]string{"m": {"a"}}, &fakeProvider{name: "a", shape: upstream.ShapeOpenAI})
	_, err := r.Route(context.Background(), upstream.Request{Model: "other"})
	require.ErrorIs(t, err, ErrNoRoute)

	r, _, _ = build(t, map[string][]string{DefaultRoute: {"a"}}, &fakeProvider{name: "a", shape: upstream.ShapeOpenAI})
	res, err := r.Route(context.Background(), upstream.Request{Model: "anything", Shape: upstream.ShapeOpenAI})
	require.NoError(t, err)
	require.Equal(t, "a", res.Provider)
}

func TestNewRejectsUnknownProvider(t *testing.T) {
	t.Parallel()
	_, err := New(map[string][]string{"m": {"ghost"}}, map[string]Provider{}, map[string]Breaker{}, nil)
	require.Error(t, err)
}
