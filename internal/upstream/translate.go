package upstream

import (
	"encoding/json"
	"fmt"
	"strings"
)

// defaultMaxTokens is used when an OpenAI-shaped request (where max_tokens is
// optional) is sent to Anthropic (where it is required).
const defaultMaxTokens = 1024

// Translate converts a request body between the OpenAI and Anthropic shapes.
//
// This is a deliberately minimal translation that covers the common subset:
//   - model, stream, temperature, top_p, max_tokens (defaulted to 1024 when
//     going to Anthropic), stop <-> stop_sequences;
//   - messages with string content or text content parts; system messages are
//     merged into Anthropic's top-level `system` string and back.
//
// Limits (not translated, dropped silently): tools / tool_choice / tool
// results, images and other non-text content parts, response_format, n,
// logprobs, metadata, thinking parameters. Tools are only passed through when
// client shape and provider shape match (no translation happens then).
func Translate(body []byte, from, to Shape) ([]byte, error) {
	if from == to {
		return body, nil
	}
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("decoding request body: %w", err)
	}
	var out map[string]any
	switch {
	case from == ShapeOpenAI && to == ShapeAnthropic:
		out = openAIToAnthropic(in)
	case from == ShapeAnthropic && to == ShapeOpenAI:
		out = anthropicToOpenAI(in)
	default:
		return nil, fmt.Errorf("unsupported translation %s -> %s", from, to)
	}
	return json.Marshal(out)
}

func openAIToAnthropic(in map[string]any) map[string]any {
	out := map[string]any{"model": in["model"]}
	copyKeys(in, out, "stream", "temperature", "top_p")
	if v, ok := in["max_tokens"]; ok {
		out["max_tokens"] = v
	} else if v, ok := in["max_completion_tokens"]; ok {
		out["max_tokens"] = v
	} else {
		out["max_tokens"] = defaultMaxTokens
	}
	if v, ok := in["stop"]; ok {
		switch s := v.(type) {
		case string:
			out["stop_sequences"] = []any{s}
		case []any:
			out["stop_sequences"] = s
		}
	}
	var system []string
	msgs := []any{}
	for _, m := range asSlice(in["messages"]) {
		msg, _ := m.(map[string]any)
		role, _ := msg["role"].(string)
		text := ContentText(msg["content"])
		switch role {
		case "system", "developer":
			system = append(system, text)
		case "user", "assistant":
			msgs = append(msgs, map[string]any{"role": role, "content": text})
		}
	}
	if len(system) > 0 {
		out["system"] = strings.Join(system, "\n")
	}
	out["messages"] = msgs
	return out
}

func anthropicToOpenAI(in map[string]any) map[string]any {
	out := map[string]any{"model": in["model"]}
	copyKeys(in, out, "stream", "temperature", "top_p", "max_tokens")
	if v, ok := in["stop_sequences"]; ok {
		out["stop"] = v
	}
	msgs := []any{}
	if sys := ContentText(in["system"]); sys != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sys})
	}
	for _, m := range asSlice(in["messages"]) {
		msg, _ := m.(map[string]any)
		role, _ := msg["role"].(string)
		msgs = append(msgs, map[string]any{"role": role, "content": ContentText(msg["content"])})
	}
	out["messages"] = msgs
	return out
}

// TranslateResponse converts a non-streaming response body from the
// provider's shape to the client's shape. Only text content, stop reason and
// usage are carried over; tool calls are dropped.
func TranslateResponse(body []byte, from, to Shape) ([]byte, error) {
	if from == to {
		return body, nil
	}
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("decoding response body: %w", err)
	}
	usage, _ := in["usage"].(map[string]any)
	var out map[string]any
	switch {
	case from == ShapeAnthropic && to == ShapeOpenAI:
		stop, _ := in["stop_reason"].(string)
		pt, ct := num(usage["input_tokens"]), num(usage["output_tokens"])
		out = map[string]any{
			"id": in["id"], "object": "chat.completion", "model": in["model"],
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": ContentText(in["content"])},
				"finish_reason": map[string]string{"end_turn": "stop", "stop_sequence": "stop", "max_tokens": "length"}[stop],
			}},
			"usage": map[string]any{"prompt_tokens": pt, "completion_tokens": ct, "total_tokens": pt + ct},
		}
	case from == ShapeOpenAI && to == ShapeAnthropic:
		var text, finish string
		if choices := asSlice(in["choices"]); len(choices) > 0 {
			c, _ := choices[0].(map[string]any)
			msg, _ := c["message"].(map[string]any)
			text = ContentText(msg["content"])
			finish, _ = c["finish_reason"].(string)
		}
		out = map[string]any{
			"id": in["id"], "type": "message", "role": "assistant", "model": in["model"],
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": map[string]string{"stop": "end_turn", "length": "max_tokens"}[finish],
			"usage":       map[string]any{"input_tokens": num(usage["prompt_tokens"]), "output_tokens": num(usage["completion_tokens"])},
		}
	default:
		return nil, fmt.Errorf("unsupported translation %s -> %s", from, to)
	}
	return json.Marshal(out)
}

// InjectIncludeUsage sets stream_options.include_usage=true on an OpenAI-shaped
// body so the final chunk carries token usage (ADR-004).
func InjectIncludeUsage(body []byte) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("decoding request body: %w", err)
	}
	opts, _ := in["stream_options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	opts["include_usage"] = true
	in["stream_options"] = opts
	return json.Marshal(in)
}

// ContentText flattens a message content field (string, or array of content
// parts in either provider's format) into plain text. Non-text parts are dropped.
func ContentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, p := range c {
			part, _ := p.(map[string]any)
			if t, ok := part["text"].(string); ok {
				if sb.Len() > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString(t)
			}
		}
		return sb.String()
	}
	return ""
}

func copyKeys(from, to map[string]any, keys ...string) {
	for _, k := range keys {
		if v, ok := from[k]; ok {
			to[k] = v
		}
	}
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}
