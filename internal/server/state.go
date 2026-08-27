package server

import (
	"context"
	"net/http"
	"time"

	"github.com/krishnanagpal/llm-gateway/internal/auth"
)

// reqInfo is the minimal view of the request body the middlewares need.
type reqInfo struct {
	Model  string
	Stream bool
	// Prompt is the last user message as text; used as the semantic cache key.
	Prompt string
}

// usage is what the upstream reported for a request.
type usage struct {
	input, output int
	ok            bool
}

// state is the one per-request value shared along the middleware chain. The
// first middleware creates it; later ones mutate the pointer.
type state struct {
	requestID string
	start     time.Time
	sw        *statusWriter

	key       auth.Key
	body      []byte
	info      reqInfo
	estTokens int

	provider string
	attempts int
	upstream time.Duration
	usage    usage
}

type ctxKey struct{}

func withState(ctx context.Context, st *state) context.Context {
	return context.WithValue(ctx, ctxKey{}, st)
}

func stateFrom(ctx context.Context) *state {
	st, _ := ctx.Value(ctxKey{}).(*state)
	if st == nil {
		// Only reachable if a handler is mounted outside the chain; keep callers nil-safe.
		return &state{start: time.Now(), sw: &statusWriter{}}
	}
	return st
}

// statusWriter records the status code and keeps http.Flusher reachable so
// streaming still flushes per frame through the wrapper.
type statusWriter struct {
	http.ResponseWriter
	status  int
	written bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.written {
		w.status = code
		w.written = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.written {
		w.status = http.StatusOK
		w.written = true
	}
	return w.ResponseWriter.Write(b)
}

// Flush implements http.Flusher.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap supports http.ResponseController.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// recorder tees the response body into a buffer (up to limit bytes) so the
// idempotency and cache middlewares can store what the client received.
type recorder struct {
	http.ResponseWriter
	status   int
	buf      []byte
	limit    int64
	overflow bool
}

func newRecorder(w http.ResponseWriter, limit int64) *recorder {
	return &recorder{ResponseWriter: w, status: http.StatusOK, limit: limit}
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.overflow {
		if int64(len(r.buf)+len(b)) > r.limit {
			r.overflow = true
			r.buf = nil
		} else {
			r.buf = append(r.buf, b...)
		}
	}
	return r.ResponseWriter.Write(b)
}

// Flush implements http.Flusher.
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap supports http.ResponseController.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
