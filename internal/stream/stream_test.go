package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type flushRecorder struct {
	bytes.Buffer
	flushes int
}

func (f *flushRecorder) Flush() { f.flushes++ }

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	// Fixtures are stored with LF; normalise in case git checked out CRLF.
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

func TestCopyPassthroughAndUsage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		file          string
		parser        UsageParser
		wantIn        int
		wantOut       int
		wantFrames    int
		wantOkPartial bool // ok after dropping the last two frames
	}{
		{"anthropic", "anthropic_stream.txt", NewAnthropicParser(), 25, 15, 8, false},
		{"openai", "openai_stream.txt", NewOpenAIParser(), 12, 8, 6, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := fixture(t, tc.file)
			var w flushRecorder
			n, err := Copy(context.Background(), &w, bytes.NewReader(src), tc.parser)
			require.NoError(t, err)
			require.Equal(t, int64(len(src)), n)
			require.Equal(t, src, w.Bytes(), "stream must be byte-exact")
			require.Equal(t, tc.wantFrames, w.flushes, "one flush per frame")
			in, out, ok := tc.parser.Usage()
			require.True(t, ok)
			require.Equal(t, tc.wantIn, in)
			require.Equal(t, tc.wantOut, out)
		})
	}
}

func TestCopyTruncatedStreamIsNotOk(t *testing.T) {
	t.Parallel()
	src := fixture(t, "anthropic_stream.txt")
	cut := bytes.Index(src, []byte("event: message_delta"))
	p := NewAnthropicParser()
	var w bytes.Buffer
	_, err := Copy(context.Background(), &w, bytes.NewReader(src[:cut]), p)
	require.NoError(t, err)
	require.Equal(t, src[:cut], w.Bytes())
	in, _, ok := p.Usage()
	require.False(t, ok, "no message_delta means usage is estimated")
	require.Equal(t, 25, in, "input tokens from message_start still known")
}

func TestCopyCRLFAndNoTrailingNewline(t *testing.T) {
	t.Parallel()
	src := "data: {\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\r\n\r\ndata: [DONE]"
	p := NewOpenAIParser()
	var w flushRecorder
	_, err := Copy(context.Background(), &w, strings.NewReader(src), p)
	require.NoError(t, err)
	require.Equal(t, src, w.String())
	require.Equal(t, 2, w.flushes)
	_, out, ok := p.Usage()
	require.True(t, ok)
	require.Equal(t, 2, out)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestCopyUpstreamError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	var w bytes.Buffer
	_, err := Copy(context.Background(), &w, io.MultiReader(strings.NewReader("data: x\n\n"), errReader{boom}), NewOpenAIParser())
	require.ErrorIs(t, err, boom)
	require.Equal(t, "data: x\n\n", w.String(), "frames before the error are delivered")
}

func TestParseBody(t *testing.T) {
	t.Parallel()
	in, out, ok := NewAnthropicParser().ParseBody([]byte(`{"usage":{"input_tokens":3,"output_tokens":4}}`))
	require.True(t, ok)
	require.Equal(t, []int{3, 4}, []int{in, out})

	in, out, ok = NewOpenAIParser().ParseBody([]byte(`{"usage":{"prompt_tokens":5,"completion_tokens":6}}`))
	require.True(t, ok)
	require.Equal(t, []int{5, 6}, []int{in, out})

	_, _, ok = NewOpenAIParser().ParseBody([]byte(`{"choices":[]}`))
	require.False(t, ok)
}
