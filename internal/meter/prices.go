package meter

import (
	"encoding/json"
	"fmt"
)

// Price is USD per one million tokens.
type Price struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// Prices maps model name to Price.
type Prices map[string]Price

const tokensPerMillion = 1_000_000

// DefaultPrices is the built-in price table; PRICES_JSON overrides per model.
// Numbers are list prices at the time of writing and are expected to drift;
// operators should set PRICES_JSON rather than rely on these.
func DefaultPrices() Prices {
	return Prices{
		"claude-sonnet-5-5": {Input: 3, Output: 15},
		"claude-opus-4-5":   {Input: 15, Output: 75},
		"claude-haiku-4-5":  {Input: 1, Output: 5},
		"gpt-4o":            {Input: 2.5, Output: 10},
		"gpt-4o-mini":       {Input: 0.15, Output: 0.6},
		"gpt-4.1":           {Input: 2, Output: 8},
		"gpt-4.1-mini":      {Input: 0.4, Output: 1.6},
	}
}

// ParsePrices merges a PRICES_JSON document over the defaults. An empty
// string returns the defaults.
func ParsePrices(raw string) (Prices, error) {
	p := DefaultPrices()
	if raw == "" {
		return p, nil
	}
	var override Prices
	if err := json.Unmarshal([]byte(raw), &override); err != nil {
		return nil, fmt.Errorf("parsing PRICES_JSON: %w", err)
	}
	for model, price := range override {
		p[model] = price
	}
	return p, nil
}

// Cost returns the USD cost of a request; unknown models cost 0.
func (p Prices) Cost(model string, inputTokens, outputTokens int) float64 {
	price, ok := p[model]
	if !ok {
		return 0
	}
	return (float64(inputTokens)*price.Input + float64(outputTokens)*price.Output) / tokensPerMillion
}
