package stream

import (
	"bytes"
	"encoding/json"
)

// OpenAIParser reads usage from the final Chat Completions chunk, which is
// only sent when stream_options.include_usage is set (ADR-004); the gateway
// injects that option in internal/upstream.
type OpenAIParser struct {
	input, output int
	ok            bool
}

// NewOpenAIParser returns an empty parser.
func NewOpenAIParser() *OpenAIParser { return &OpenAIParser{} }

type openAIUsage struct {
	PromptTokens     *int `json:"prompt_tokens"`
	CompletionTokens *int `json:"completion_tokens"`
}

// Feed implements UsageParser.
func (p *OpenAIParser) Feed(frame []byte) {
	payload := dataPayload(frame)
	if payload == nil || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	p.ParseBody(payload)
}

// Usage implements UsageParser.
func (p *OpenAIParser) Usage() (int, int, bool) { return p.input, p.output, p.ok }

// ParseBody extracts usage from a chunk or a non-streaming completion body.
func (p *OpenAIParser) ParseBody(body []byte) (int, int, bool) {
	var resp struct {
		Usage *openAIUsage `json:"usage"`
	}
	if json.Unmarshal(body, &resp) != nil || resp.Usage == nil {
		return p.Usage()
	}
	if resp.Usage.PromptTokens != nil {
		p.input = *resp.Usage.PromptTokens
	}
	if resp.Usage.CompletionTokens != nil {
		p.output = *resp.Usage.CompletionTokens
		p.ok = true
	}
	return p.Usage()
}
