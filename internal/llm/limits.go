package llm

import (
	"encoding/json"
	"math"
)

// Output-token limits follow pi's clamp (packages/ai simple-options.ts): a request's max_tokens
// is capped so the estimated input plus a safety margin plus the output still fit the model's
// context window. Providers count the input with their own tokenizer and reject input + max_tokens
// above the window; an overstated value silently wedged long sessions. window <= 0 means "unknown
// window": the cap is disabled and the request keeps its max_tokens as is.
const (
	// DefaultMaxTokens is the output cap for a model with no configured params (pi's fallback).
	DefaultMaxTokens = 16384
	// contextSafetyTokens is the fixed margin kept below the window for the provider's tokenizer.
	contextSafetyTokens = 4096
	// contextSafetyRatio is the margin as a share of the estimated input.
	contextSafetyRatio = 0.15
	// minOutputWithRatioMargin: when less room than this is left, keep the fixed margin instead,
	// so a nearly full window still returns a useful answer.
	minOutputWithRatioMargin = 32768
	minMaxTokens             = 1
)

// estimateInputTokens approximates the prompt size the way pi does: ~4 characters per token.
func estimateInputTokens(system string, msgs []Msg, tools []Tool) int {
	chars := len(system)
	for _, m := range msgs {
		for _, b := range m.Content {
			chars += len(b.Text) + len(b.Content) + len(b.Input)
		}
	}
	for _, t := range tools {
		chars += len(t.Name) + len(t.Description) + 256
		if b, err := json.Marshal(t.InputSchema); err == nil {
			chars += len(b)
		}
	}
	return chars/4 + 1
}

// clampMaxTokens mirrors pi: margin = max(4096, 15% of the input); room = window - input - margin;
// near the top of the window room falls back to min(32768, window - input - 4096); the result is
// min(want, max(1, room)).
func clampMaxTokens(window, want int, system string, msgs []Msg, tools []Tool) int {
	if window <= 0 {
		return maxInt(minMaxTokens, want)
	}
	input := estimateInputTokens(system, msgs, tools)
	margin := int(math.Ceil(float64(input) * contextSafetyRatio))
	if margin < contextSafetyTokens {
		margin = contextSafetyTokens
	}
	room := window - input - margin
	if room < minOutputWithRatioMargin {
		room = minInt(minOutputWithRatioMargin, window-input-contextSafetyTokens)
	}
	return minInt(want, maxInt(minMaxTokens, room))
}

// maxTokensParam reads a max_tokens override from merged request params; JSON numbers arrive as float64.
func maxTokensParam(params map[string]any) (int, bool) {
	switch v := params["max_tokens"].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

// withMaxTokens picks the effective output cap (explicit field, then merged params, then the
// default), clamps it into the window and stores it back into the merged params, so the merge
// into the request body cannot undo the clamp.
func withMaxTokens(r Request, merged map[string]any) (int, map[string]any) {
	eff := r.MaxTokens
	if eff == 0 {
		eff = DefaultMaxTokens
	}
	if v, ok := maxTokensParam(merged); ok && v > 0 {
		eff = v
	}
	eff = clampMaxTokens(r.Window, eff, r.System, r.Messages, r.Tools)
	if merged == nil {
		merged = map[string]any{}
	}
	merged["max_tokens"] = eff
	return eff, merged
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
