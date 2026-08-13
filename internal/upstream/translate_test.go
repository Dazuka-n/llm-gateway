package upstream

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

func TestTranslateRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		from, to Shape
		in       string
		check    func(t *testing.T, out map[string]any)
	}{
		{
			name: "openai to anthropic merges system and defaults max_tokens",
			from: ShapeOpenAI, to: ShapeAnthropic,
			in: `{"model":"m","stream":true,"temperature":0.2,"stop":"END","messages":[
				{"role":"system","content":"be brief"},
				{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"x"}}]},
				{"role":"assistant","content":"hello"}]}`,
			check: func(t *testing.T, out map[string]any) {
				require.Equal(t, "be brief", out["system"])
				require.EqualValues(t, defaultMaxTokens, out["max_tokens"])
				require.Equal(t, true, out["stream"])
				require.Equal(t, []any{"END"}, out["stop_sequences"])
				msgs := out["messages"].([]any)
				require.Len(t, msgs, 2)
				require.Equal(t, "hi", msgs[0].(map[string]any)["content"])
				require.Equal(t, "assistant", msgs[1].(map[string]any)["role"])
				_, hasTools := out["tools"]
				require.False(t, hasTools)
			},
		},
		{
			name: "openai to anthropic keeps explicit max_tokens",
			from: ShapeOpenAI, to: ShapeAnthropic,
			in: `{"model":"m","max_tokens":5,"messages":[]}`,
			check: func(t *testing.T, out map[string]any) {
				require.EqualValues(t, 5, out["max_tokens"])
			},
		},
		{
			name: "anthropic to openai lifts system into first message",
			from: ShapeAnthropic, to: ShapeOpenAI,
			in: `{"model":"m","max_tokens":10,"stop_sequences":["x"],"system":[{"type":"text","text":"sys"}],
				"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`,
			check: func(t *testing.T, out map[string]any) {
				msgs := out["messages"].([]any)
				require.Len(t, msgs, 2)
				require.Equal(t, map[string]any{"role": "system", "content": "sys"}, msgs[0])
				require.Equal(t, "a\nb", msgs[1].(map[string]any)["content"])
				require.EqualValues(t, 10, out["max_tokens"])
				require.Equal(t, []any{"x"}, out["stop"])
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := Translate([]byte(tc.in), tc.from, tc.to)
			require.NoError(t, err)
			tc.check(t, decode(t, out))
		})
	}

	t.Run("same shape is byte identical", func(t *testing.T) {
		t.Parallel()
		in := []byte(`{"model":"m", "tools":[{"x":1}]}`)
		out, err := Translate(in, ShapeOpenAI, ShapeOpenAI)
		require.NoError(t, err)
		require.Equal(t, in, out)
	})
	t.Run("invalid json", func(t *testing.T) {
		t.Parallel()
		_, err := Translate([]byte(`{`), ShapeOpenAI, ShapeAnthropic)
		require.Error(t, err)
	})
}

func TestTranslateResponse(t *testing.T) {
	t.Parallel()
	t.Run("anthropic to openai", func(t *testing.T) {
		t.Parallel()
		in := `{"id":"msg_1","model":"m","stop_reason":"max_tokens","content":[{"type":"text","text":"hey"}],"usage":{"input_tokens":3,"output_tokens":7}}`
		out, err := TranslateResponse([]byte(in), ShapeAnthropic, ShapeOpenAI)
		require.NoError(t, err)
		m := decode(t, out)
		require.Equal(t, "chat.completion", m["object"])
		choice := m["choices"].([]any)[0].(map[string]any)
		require.Equal(t, "length", choice["finish_reason"])
		require.Equal(t, "hey", choice["message"].(map[string]any)["content"])
		require.EqualValues(t, 10, m["usage"].(map[string]any)["total_tokens"])
	})
	t.Run("openai to anthropic", func(t *testing.T) {
		t.Parallel()
		in := `{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"yo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":4}}`
		out, err := TranslateResponse([]byte(in), ShapeOpenAI, ShapeAnthropic)
		require.NoError(t, err)
		m := decode(t, out)
		require.Equal(t, "message", m["type"])
		require.Equal(t, "end_turn", m["stop_reason"])
		require.Equal(t, "yo", m["content"].([]any)[0].(map[string]any)["text"])
		require.EqualValues(t, 4, m["usage"].(map[string]any)["output_tokens"])
	})
}

func TestInjectIncludeUsage(t *testing.T) {
	t.Parallel()
	out, err := InjectIncludeUsage([]byte(`{"stream":true,"stream_options":{"foo":1}}`))
	require.NoError(t, err)
	m := decode(t, out)
	opts := m["stream_options"].(map[string]any)
	require.Equal(t, true, opts["include_usage"])
	require.EqualValues(t, 1, opts["foo"])
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	out, err := Prepare(Request{Shape: ShapeOpenAI, Stream: true, Body: []byte(`{"stream":true}`)}, ShapeOpenAI)
	require.NoError(t, err)
	require.Contains(t, string(out), `"include_usage":true`)

	body := []byte(`{"stream":false,"messages":[]}`)
	out, err = Prepare(Request{Shape: ShapeAnthropic, Body: body}, ShapeAnthropic)
	require.NoError(t, err)
	require.Equal(t, body, out, "same shape non-stream passes through untouched")
}
