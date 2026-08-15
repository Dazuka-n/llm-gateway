// Package stream copies Server-Sent Events from an upstream body to the client
// byte-for-byte, flushing per frame, while a UsageParser reads token counts on
// the side (ADR-004).
package stream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/krishnanagpal/llm-gateway/internal/metrics"
)

// readBuffer is the bufio size for the upstream body; frames larger than this
// are still handled because ReadBytes grows as needed.
const readBuffer = 32 << 10

// UsageParser is fed every SSE frame and reports the token usage it has seen.
type UsageParser interface {
	// Feed receives one complete frame (all lines up to and excluding the blank line).
	Feed(frame []byte)
	// Usage returns the input/output tokens seen so far; ok is false until an
	// output count has arrived.
	Usage() (input, output int, ok bool)
}

// Copy streams SSE frames from r to w, flushing after each frame, and feeds
// each frame to p. It returns the number of bytes written. The caller's
// context cancels the upstream read when the client disconnects.
func Copy(ctx context.Context, w io.Writer, r io.Reader, p UsageParser) (int64, error) {
	metrics.StreamActive.Inc()
	defer metrics.StreamActive.Dec()

	flusher, _ := w.(http.Flusher)
	br := bufio.NewReaderSize(r, readBuffer)
	var frame bytes.Buffer
	var written int64

	emit := func() error {
		if frame.Len() == 0 {
			return nil
		}
		n, err := w.Write(frame.Bytes())
		written += int64(n)
		if err != nil {
			return fmt.Errorf("writing frame to client: %w", err)
		}
		if flusher != nil {
			flusher.Flush()
		}
		p.Feed(bytes.TrimRight(frame.Bytes(), "\r\n"))
		frame.Reset()
		return nil
	}

	for {
		line, err := br.ReadBytes('\n')
		frame.Write(line)
		if len(line) > 0 && isBlank(line) {
			if err := emit(); err != nil {
				return written, err
			}
		}
		if err != nil {
			if emitErr := emit(); emitErr != nil {
				return written, emitErr
			}
			if errors.Is(err, io.EOF) {
				return written, nil
			}
			if ctx.Err() != nil {
				return written, fmt.Errorf("stream cancelled: %w", ctx.Err())
			}
			return written, fmt.Errorf("reading upstream stream: %w", err)
		}
	}
}

func isBlank(line []byte) bool {
	return bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n"))
}

// dataPayload extracts the concatenated `data:` payload of a frame, or nil.
func dataPayload(frame []byte) []byte {
	var out []byte
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))
		if out != nil {
			out = append(out, '\n')
		}
		out = append(out, payload...)
	}
	return out
}
