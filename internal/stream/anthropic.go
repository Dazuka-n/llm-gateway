package stream

import "encoding/json"

// AnthropicParser reads usage from Messages API events: input tokens arrive in
// message_start, the final output count in message_delta (ADR-004).
type AnthropicParser struct {
	input, output int
	ok            bool
}

// NewAnthropicParser returns an empty parser.
func NewAnthropicParser() *AnthropicParser { return &AnthropicParser{} }

type anthropicEvent struct {
	Type    string `json:"type"`
	Message struct {
		Usage anthropicUsage `json:"usage"`
	} `json:"message"`
	Usage anthropicUsage `json:"usage"`
}

type anthropicUsage struct {
	InputTokens  *int `json:"input_tokens"`
	OutputTokens *int `json:"output_tokens"`
}

// Feed implements UsageParser.
func (p *AnthropicParser) Feed(frame []byte) {
	payload := dataPayload(frame)
	if payload == nil {
		return
	}
	var ev anthropicEvent
	if json.Unmarshal(payload, &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		p.apply(ev.Message.Usage, false)
	case "message_delta":
		p.apply(ev.Usage, true)
	}
}

func (p *AnthropicParser) apply(u anthropicUsage, final bool) {
	if u.InputTokens != nil {
		p.input = *u.InputTokens
	}
	if u.OutputTokens != nil {
		p.output = *u.OutputTokens
		if final {
			p.ok = true
		}
	}
}

// Usage implements UsageParser.
func (p *AnthropicParser) Usage() (int, int, bool) { return p.input, p.output, p.ok }

// ParseBody extracts usage from a non-streaming Messages API response.
func (p *AnthropicParser) ParseBody(body []byte) (int, int, bool) {
	var resp struct {
		Usage anthropicUsage `json:"usage"`
	}
	if json.Unmarshal(body, &resp) != nil || resp.Usage.OutputTokens == nil {
		return 0, 0, false
	}
	p.apply(resp.Usage, true)
	return p.Usage()
}
