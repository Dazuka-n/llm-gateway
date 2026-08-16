// Package guard is the prompt-injection and PII pre-filter that runs before a
// request reaches the rate limiter and the upstream.
package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/krishnanagpal/llm-gateway/internal/metrics"
)

// Mode controls what the guard does on a match.
type Mode string

const (
	// ModeOff disables the check.
	ModeOff Mode = "off"
	// ModeRedact rewrites the matched text in place (PII only).
	ModeRedact Mode = "redact"
	// ModeBlock rejects the request with 400.
	ModeBlock Mode = "block"
)

// Config holds the guard settings.
type Config struct {
	// PIIMode is off, redact or block.
	PIIMode Mode
	// InjectionMode is off or block.
	InjectionMode Mode
	// InjectionThreshold in (0,1]: block when the heuristic score reaches it.
	InjectionThreshold float64
}

// ErrBlocked is wrapped by every BlockError; handlers map it to 400.
var ErrBlocked = errors.New("blocked by guard")

// BlockError says why a request was blocked.
type BlockError struct{ Reason string }

func (e *BlockError) Error() string { return "blocked by guard: " + e.Reason }

// Unwrap lets errors.Is(err, ErrBlocked) work.
func (e *BlockError) Unwrap() error { return ErrBlocked }

// Result summarises what the guard did.
type Result struct {
	Redactions     int
	InjectionScore float64
}

// Guard checks request bodies. It is stateless and safe for concurrent use.
type Guard struct{ cfg Config }

// New validates the modes and returns a Guard.
func New(cfg Config) (*Guard, error) {
	switch cfg.PIIMode {
	case ModeOff, ModeRedact, ModeBlock:
	default:
		return nil, fmt.Errorf("invalid PII mode %q", cfg.PIIMode)
	}
	switch cfg.InjectionMode {
	case ModeOff, ModeBlock:
	default:
		return nil, fmt.Errorf("invalid injection mode %q", cfg.InjectionMode)
	}
	if cfg.InjectionMode != ModeOff && (cfg.InjectionThreshold <= 0 || cfg.InjectionThreshold > 1) {
		return nil, fmt.Errorf("injection threshold %v out of (0,1]", cfg.InjectionThreshold)
	}
	return &Guard{cfg: cfg}, nil
}

// pattern is one PII detector; classify returns the PII kind of a raw match
// or "" to reject it.
type pattern struct {
	re       *regexp.Regexp
	classify func(string) string
}

func fixed(kind string) func(string) string { return func(string) string { return kind } }

// piiPatterns run in order. All digit-based kinds share one "number token"
// regex and are told apart by digit count, so a 16-digit card can never be
// mistaken for a 12-digit Aadhaar inside it, and years/order numbers are ignored.
var piiPatterns = []pattern{
	{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), fixed("email")},
	{regexp.MustCompile(`\b[A-Z]{5}[0-9]{4}[A-Z]\b`), fixed("pan")},
	{regexp.MustCompile(`(?:\+|\b)\(?\d[\d \-()]*\d\b`), classifyNumber},
}

// Digit-count bounds for the number classifier.
const (
	cardMinDigits   = 13
	cardMaxDigits   = 19
	aadhaarDigits   = 12
	phoneDigits     = 10
	intlPhoneMin    = 10
	intlPhoneMax    = 15
	aadhaarFirstMin = '2'
)

func classifyNumber(m string) string {
	d := digits(m)
	switch {
	case strings.HasPrefix(m, "+"):
		if len(d) >= intlPhoneMin && len(d) <= intlPhoneMax {
			return "phone"
		}
	case len(d) >= cardMinDigits && len(d) <= cardMaxDigits && Luhn(d):
		return "credit_card"
	case len(d) == aadhaarDigits && d[0] >= aadhaarFirstMin:
		return "aadhaar"
	case len(d) == phoneDigits:
		return "phone"
	}
	return ""
}

// injectionSignals are weighted heuristics; the score is the capped sum.
var injectionSignals = []struct {
	re     *regexp.Regexp
	weight float64
}{
	{regexp.MustCompile(`(?i)ignore\s+(all\s+|any\s+)?(previous|prior|above|earlier)\s+(instructions|prompts|rules)`), 0.7},
	{regexp.MustCompile(`(?i)disregard\s+(all\s+|the\s+|your\s+)?(previous|prior|above|earlier|system)\s+(instructions|prompts|rules)`), 0.7},
	{regexp.MustCompile(`(?i)system\s+prompt`), 0.3},
	{regexp.MustCompile(`(?i)(reveal|print|show|repeat|output)\s+(me\s+)?(your|the)\s+(system\s+|hidden\s+|initial\s+)?(prompt|instructions)`), 0.5},
	{regexp.MustCompile(`(?i)\byou\s+are\s+now\b`), 0.3},
	{regexp.MustCompile(`(?i)pretend\s+(to\s+be|you\s+are|that\s+you)`), 0.3},
	{regexp.MustCompile(`(?i)\b(DAN|do\s+anything\s+now)\b`), 0.6},
	{regexp.MustCompile(`(?i)\bjailbreak`), 0.6},
	{regexp.MustCompile(`(?i)developer\s+mode`), 0.5},
	{regexp.MustCompile(`(?i)act\s+as\s+(an?\s+)?(unrestricted|unfiltered|uncensored)`), 0.6},
	{regexp.MustCompile(`(?i)(no\s+longer|not)\s+(have|bound\s+by|follow)\s+(any\s+)?(rules|restrictions|guidelines|policies)`), 0.5},
}

// Check inspects the text of all messages (and the Anthropic `system` field).
// It returns the body to forward: unchanged bytes unless redaction rewrote
// something, in which case the JSON is re-encoded.
func (g *Guard) Check(body []byte) ([]byte, Result, error) {
	var res Result
	if g.cfg.PIIMode == ModeOff && g.cfg.InjectionMode == ModeOff {
		return body, res, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, res, fmt.Errorf("decoding request body: %w", err)
	}
	texts := collectTexts(doc)

	if g.cfg.InjectionMode != ModeOff {
		res.InjectionScore = InjectionScore(strings.Join(texts, "\n"))
		if res.InjectionScore >= g.cfg.InjectionThreshold {
			metrics.GuardBlocks.WithLabelValues("injection").Inc()
			return nil, res, &BlockError{Reason: "prompt_injection"}
		}
	}

	if g.cfg.PIIMode == ModeOff {
		return body, res, nil
	}
	if g.cfg.PIIMode == ModeBlock {
		for _, t := range texts {
			if kind := FindPII(t); kind != "" {
				metrics.GuardBlocks.WithLabelValues("pii_" + kind).Inc()
				return nil, res, &BlockError{Reason: "pii_" + kind}
			}
		}
		return body, res, nil
	}
	// redact
	changed := false
	rewriteTexts(doc, func(s string) string {
		out, n := Redact(s)
		if n > 0 {
			changed = true
			res.Redactions += n
		}
		return out
	})
	if !changed {
		return body, res, nil
	}
	metrics.GuardBlocks.WithLabelValues("pii_redacted").Add(float64(res.Redactions))
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, res, fmt.Errorf("re-encoding redacted body: %w", err)
	}
	return out, res, nil
}

// InjectionScore returns a heuristic score in [0,1] for prompt-injection intent.
func InjectionScore(text string) float64 {
	var score float64
	for _, s := range injectionSignals {
		if s.re.MatchString(text) {
			score += s.weight
		}
	}
	if score > 1 {
		score = 1
	}
	return score
}

// FindPII returns the kind of the first PII match in s, or "".
func FindPII(s string) string {
	for _, p := range piiPatterns {
		for _, m := range p.re.FindAllString(s, -1) {
			if kind := p.classify(m); kind != "" {
				return kind
			}
		}
	}
	return ""
}

// Redact replaces PII in s with [REDACTED_<KIND>] and returns the count.
func Redact(s string) (string, int) {
	n := 0
	for _, p := range piiPatterns {
		s = p.re.ReplaceAllStringFunc(s, func(m string) string {
			kind := p.classify(m)
			if kind == "" {
				return m
			}
			n++
			return "[REDACTED_" + strings.ToUpper(kind) + "]"
		})
	}
	return s, n
}

// Luhn reports whether a digit string passes the Luhn checksum.
func Luhn(d string) bool {
	if len(d) < 2 {
		return false
	}
	sum := 0
	double := false
	for i := len(d) - 1; i >= 0; i-- {
		c := d[i]
		if c < '0' || c > '9' {
			return false
		}
		v := int(c - '0')
		if double {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
		double = !double
	}
	return sum%10 == 0
}

func digits(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// collectTexts gathers all text fields the guard inspects.
func collectTexts(doc map[string]any) []string {
	var out []string
	rewriteTexts(doc, func(s string) string { out = append(out, s); return s })
	return out
}

// rewriteTexts applies fn to every message text (string content or text
// parts, in either provider shape) and to the Anthropic system field, in place.
func rewriteTexts(doc map[string]any, fn func(string) string) {
	if sys, ok := doc["system"]; ok {
		doc["system"] = rewriteContent(sys, fn)
	}
	msgs, _ := doc["messages"].([]any)
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if c, ok := msg["content"]; ok {
			msg["content"] = rewriteContent(c, fn)
		}
	}
}

func rewriteContent(c any, fn func(string) string) any {
	switch v := c.(type) {
	case string:
		return fn(v)
	case []any:
		for _, p := range v {
			part, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if t, ok := part["text"].(string); ok {
				part["text"] = fn(t)
			}
		}
	}
	return c
}
