// This file connects the runner to the shared context pruning in internal/ctxprune.
//
// Pruning only changes the messages sent to the model for one call. The
// runner's own history, call log and stored results are never modified, so the
// full output stays available by result ID.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/ctxprune"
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

// pruneMessages returns the messages to send for one model call. fixedBytes is
// the size of the goal and instructions that are sent in addition to messages.
func (r *Runner) pruneMessages(ctx context.Context, workerID string, messages []Message, fixedBytes int) ([]Message, error) {
	cfg := r.pruningConfig()
	if cfg == nil {
		return append([]Message(nil), messages...), nil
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
		ref := messageRef(workerID, i)
		byRef[ref] = m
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
			// Workers have no result-reading tools, so point them at the only
			// thing that works: repeating the call with a narrower request.
			reload = fmt.Sprintf("result %q is stored but you cannot read it; call the tool again with a narrower request if you still need it", m.ResultID)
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
			out = append(out, Message{Kind: "guidance", Text: p.Content})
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
