// This file connects the runner to the shared context pruning in internal/ctxprune.
//
// Pruning compacts the worker's in-memory history: shortened tool results
// become placeholders and the oldest messages can become a stored summary.
// This keeps a long run inside the model window without hitting a fixed
// history ceiling. The call log and stored results are never modified, so the
// full output stays available by result ID.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/ctxprune"
	"falco/internal/workers"
)

// SetPruning enables model-aware context pruning for every worker this runner executes.
// Call it once during setup, before RunNext. Without it the runner sends its
// whole history, bounded only by the fixed byte ceiling.
func (r *Runner) SetPruning(cfg ctxprune.Config) error {
	if err := cfg.Policy.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune = &cfg
	return nil
}

// SetWindowResolver installs a per-worker context window resolver. When set,
// the runner asks it for the window of each worker's own model instead of
// using the global pruning config window for every worker. A nil resolver
// restores the global behavior. A zero return from the resolver falls back
// to the global window.
func (r *Runner) SetWindowResolver(resolver WindowResolver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.windowResolver = resolver
}

// resolveWindow returns the context window for one worker, preferring the
// per-worker resolver over the global pruning config.
func (r *Runner) resolveWindow(ctx context.Context, definition workers.Definition) int {
	r.mu.Lock()
	resolver := r.windowResolver
	cfg := r.prune
	r.mu.Unlock()
	if resolver != nil {
		if w := resolver(ctx, definition); w > 0 {
			return w
		}
	}
	if cfg != nil {
		return cfg.Policy.WindowTokens
	}
	return 0
}

// pruningConfig returns a copy of the pruning setup, or nil when it is off.
func (r *Runner) pruningConfig() *ctxprune.Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.prune == nil {
		return nil
	}
	cfg := *r.prune
	return &cfg
}

// historyCeiling is the most history, in bytes, a worker may hold. Without
// pruning it is a fixed 512 KiB. With pruning it is the large-window ceiling:
// each worker is pruned against its own model's window (see pruneMessages),
// so the ceiling only needs to be a safety net above any model's pruning
// trigger, not a per-model value itself.
func (r *Runner) historyCeiling() int {
	cfg := r.pruningConfig()
	if cfg == nil {
		return maxHistoryBytes
	}
	return maxWindowHistoryBytes
}

// messageSize is the size a history message counts against the ceiling.
func messageSize(m Message) int {
	if m.Kind != "tool" {
		return len(m.Text)
	}
	return len(m.Text) + len(m.Tool) + 2*len(m.ToolCallID) + len(m.Arguments) + len(m.ResultID)
}

// stampRefs gives every message without one a stable reference. seq counts the
// messages of this run, so references stay unique after compaction.
func stampRefs(workerID string, messages []Message, seq *int) {
	for i := range messages {
		if messages[i].Ref == "" {
			*seq++
			messages[i].Ref = messageRef(workerID, *seq)
		}
	}
}

// pruneMessages returns the compacted history, to be used for the next model
// call and kept as the new history. fixedBytes is the size of the goal and
// instructions that are sent in addition to messages. keepRecent raises the
// configured KeepRecent when larger, so the caller can protect more recent
// messages when the tool-call budget is nearly spent. It never lowers an
// explicit setting. windowTokens overrides the global policy window when
// positive, so each worker is pruned against its own model's context window.
func (r *Runner) pruneMessages(ctx context.Context, workerID string, messages []Message, fixedBytes int, keepRecent int, windowTokens int) ([]Message, error) {
	cfg := r.pruningConfig()
	if cfg == nil {
		return append([]Message(nil), messages...), nil
	}
	if keepRecent > cfg.KeepRecent {
		cfg.KeepRecent = keepRecent
	}
	if windowTokens > 0 {
		cfg.Policy.WindowTokens = windowTokens
	}
	cfg.Policy.WindowTokens -= ctxprune.TokensForBytes(fixedBytes)
	if cfg.Policy.WindowTokens < 1 {
		return nil, fmt.Errorf("%w: model window is smaller than the worker definition", ErrLimited)
	}
	cfg.Scope = "worker:" + workerID
	neutral, tools := toNeutral(workerID, messages)
	result, err := ctxprune.Prune(ctx, neutral, *cfg)
	if errors.Is(err, ctxprune.ErrTooLarge) {
		return nil, fmt.Errorf("%w: %v", ErrLimited, err)
	}
	if err != nil {
		return nil, fmt.Errorf("prune worker context: %w", err)
	}
	return fromNeutral(result.Messages, tools), nil
}

// messageRef names the stored position of a worker message for summary sources.
func messageRef(workerID string, index int) string {
	return fmt.Sprintf("worker:%s:%d", workerID, index)
}

// toNeutral converts worker messages. Each tool message becomes a call plus its result.
// The returned slice maps a reference back to the original message.
func toNeutral(workerID string, messages []Message) ([]ctxprune.Message, map[string]Message) {
	byRef := make(map[string]Message, len(messages))
	out := make([]ctxprune.Message, 0, 2*len(messages))
	for i, m := range messages {
		ref := m.Ref
		if ref == "" {
			ref = messageRef(workerID, i)
		}
		byRef[ref] = m
		if m.Summary {
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.User, Content: m.Text, Summary: true})
			continue
		}
		if m.Kind != "tool" {
			out = append(out, ctxprune.Message{Ref: ref, Role: ctxprune.User, Content: m.Text})
			continue
		}
		reload := ""
		switch {
		case m.Tool == ctxprune.LoadSkillTool:
			var args struct {
				SkillID string `json:"skill_id"`
			}
			if json.Unmarshal([]byte(m.Arguments), &args) == nil && args.SkillID != "" {
				reload = fmt.Sprintf("call load_skill again with skill_id %q", args.SkillID)
			}
		case m.ResultID != "":
			reload = fmt.Sprintf("call read_result with result_id %q (start at 1) to read it again in parts", m.ResultID)
		}
		out = append(out,
			ctxprune.Message{Role: ctxprune.Assistant, ToolCalls: []ctxprune.ToolCall{{ID: m.ToolCallID, Name: m.Tool, Arguments: m.Arguments}}},
			ctxprune.Message{Ref: ref, Role: ctxprune.Tool, ToolCallID: m.ToolCallID, ToolName: m.Tool, Content: m.Text, Reload: reload})
	}
	return out, byRef
}

// fromNeutral maps pruned messages back to worker messages. A stored summary
// becomes a guidance message, the codec's text-only user kind.
func fromNeutral(pruned []ctxprune.Message, byRef map[string]Message) []Message {
	out := make([]Message, 0, len(pruned))
	for i := 0; i < len(pruned); i++ {
		p := pruned[i]
		switch {
		case p.Summary:
			out = append(out, Message{Kind: "guidance", Text: p.Content, Ref: p.Ref, Summary: true})
		case p.Role == ctxprune.Assistant:
			// A call is always followed by its result; the result carries the reference.
			i++
			m := byRef[pruned[i].Ref]
			m.Arguments = p.ToolCalls[0].Arguments
			m.Text = pruned[i].Content
			out = append(out, m)
		default:
			m := byRef[p.Ref]
			m.Text = p.Content
			out = append(out, m)
		}
	}
	return out
}
