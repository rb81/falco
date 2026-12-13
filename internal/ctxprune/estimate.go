// This file estimates tokens and resolves a model's context window.
//
// No tokenizer is bundled, so estimates are deliberately pessimistic: one token
// per three bytes of UTF-8 text, plus a fixed overhead per message. Counting too
// many tokens only makes pruning start a little early; counting too few could
// overflow the model's window.
package ctxprune

import (
	"encoding/json"

	"falco/internal/appconfig"
)

const (
	bytesPerToken = 3
	// messageOverhead covers role markers and framing for each message.
	messageOverhead = 4
	// callOverhead covers the function-call framing around one tool call.
	callOverhead = 8
	// DefaultWindowTokens is the conservative window used when a model's real one is unknown.
	DefaultWindowTokens = 8192
	// MaxWindowTokens bounds values read from configuration or catalogs.
	MaxWindowTokens = 10_000_000
)

// EstimateText returns a conservative token count for text.
func EstimateText(text string) int {
	return (len(text) + bytesPerToken - 1) / bytesPerToken
}

// TokensForBytes converts a byte budget to the equivalent estimated tokens.
func TokensForBytes(n int) int {
	return (n + bytesPerToken - 1) / bytesPerToken
}

// estimateMessage counts the content, tool calls and framing of one message.
func estimateMessage(m Message) int {
	n := messageOverhead + EstimateText(m.Content) + EstimateText(m.ToolCallID) + EstimateText(m.ToolName)
	for _, c := range m.ToolCalls {
		n += callOverhead + EstimateText(c.ID) + EstimateText(c.Name) + EstimateText(c.Arguments)
	}
	return n
}

// EstimateAll returns the estimated tokens of a whole message list.
func EstimateAll(messages []Message) int {
	total := 0
	for _, m := range messages {
		total += estimateMessage(m)
	}
	return total
}

// ResolveWindow picks the context window for a model. It prefers an explicit
// "context_window" (or "context_length") number in the model's options JSON,
// then the length reported by a model catalog, then DefaultWindowTokens.
// Values that are missing, non-positive or above MaxWindowTokens are ignored.
func ResolveWindow(options json.RawMessage, catalogLength int64) int {
	var opts struct {
		Window int64 `json:"context_window"`
		Length int64 `json:"context_length"`
	}
	if len(options) > 0 && json.Unmarshal(options, &opts) == nil {
		for _, v := range []int64{opts.Window, opts.Length} {
			if v > 0 && v <= MaxWindowTokens {
				return int(v)
			}
		}
	}
	if catalogLength > 0 && catalogLength <= MaxWindowTokens {
		return int(catalogLength)
	}
	return DefaultWindowTokens
}

// PolicyFor builds a Policy from the saved runtime settings and a model window.
func PolicyFor(settings appconfig.RuntimeSettings, windowTokens int) (Policy, error) {
	p := Policy{
		WindowTokens:   windowTokens,
		TriggerPercent: settings.PruneTriggerPercent,
		TargetPercent:  settings.PruneTargetPercent,
	}
	return p, p.Validate()
}
