// Package ctxprune shrinks the context sent to a model without touching stored history.
//
// One strategy serves the orchestrator and workers. Callers convert their
// messages to the neutral Message type, call Prune, and convert back. Pruning
// only changes what the model sees: every original message stays in the
// database. Content is replaced, never silently deleted, so every placeholder
// says what was removed and how to get it back. See docs/ctxprune.md.
package ctxprune

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// LoadSkillTool is the tool whose results are replaced by a "call it again" placeholder.
const LoadSkillTool = "load_skill"

// Role is the chat role of a message.
type Role string

// The roles the chat-completions codec understands.
const (
	System    Role = "system"
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)

// Marker prefixes make placeholders recognizable, which keeps pruning idempotent.
const (
	resultMarker  = "[pruned tool result"
	skillMarker   = "[pruned skill"
	summaryMarker = "[summary"
	// ArgumentsPlaceholder replaces old tool-call arguments. It is a valid JSON object.
	ArgumentsPlaceholder = `{"pruned":"arguments omitted from context; see the stored call history"}`
)

// Errors returned by Prune.
var (
	// ErrInvalidStructure means the input has a tool call without a matching result, or the reverse.
	ErrInvalidStructure = errors.New("ctxprune: invalid message structure")
	// ErrTooLarge means the context still exceeds the model window after every step.
	ErrTooLarge = errors.New("ctxprune: context does not fit the model window after pruning")
)

// ToolCall is one function call made by an assistant message.
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Message is the neutral form of one chat message.
type Message struct {
	// Ref names the stored source (for example "turn:42"); it is how originals are found again.
	Ref        string
	Role       Role
	Content    string
	ToolCalls  []ToolCall // assistant messages only
	ToolCallID string     // tool messages only
	ToolName   string     // tool messages only
	// Reload tells the model how to re-fetch a tool result that is stored elsewhere.
	// For ordinary tools an empty value means the result cannot be replaced.
	Reload string
	// Summary marks a stored-summary message produced by this package.
	Summary bool
}

// Policy holds the model window and the trigger and target thresholds.
type Policy struct {
	WindowTokens   int
	TriggerPercent int
	TargetPercent  int
}

// Config adds the optional last-resort summary step and tuning to a Policy.
type Config struct {
	Policy Policy
	// KeepRecent is the number of newest messages never pruned (default 4).
	// The window is widened so a tool result never loses its call.
	KeepRecent int
	// Summarizer and Store enable step 4; without both, step 4 is skipped.
	Summarizer Summarizer
	Store      SummaryStore
	// Scope separates summaries of different conversations or workers in the store.
	Scope string
	// MaxSummaryBytes bounds a stored summary (default 6000).
	MaxSummaryBytes int
}

// Stats reports what one Prune call did.
type Stats struct {
	TokensBefore int
	TokensAfter  int
	Results      int // tool results replaced (step 1)
	Skills       int // skill results replaced (step 2)
	Arguments    int // tool-call arguments replaced (step 3)
	Summarized   int // messages replaced by stored summaries (step 4)
}

// Result is the pruned message list and its statistics.
type Result struct {
	Messages []Message
	Stats    Stats
}

// Validate checks the policy values.
func (p Policy) Validate() error {
	if p.WindowTokens < 1 || p.TargetPercent < 1 || p.TargetPercent >= p.TriggerPercent || p.TriggerPercent > 100 {
		return errors.New("ctxprune: invalid policy")
	}
	return nil
}

// Trigger is the token count above which pruning starts.
func (p Policy) Trigger() int { return p.WindowTokens * p.TriggerPercent / 100 }

// Target is the token count pruning tries to reach.
func (p Policy) Target() int { return p.WindowTokens * p.TargetPercent / 100 }

// Prune applies the pruning steps in order until the context is at or below the
// target, but only when it is above the trigger. The input is not modified. The
// same input always gives the same output, and pruning the output again changes
// nothing further. On ErrTooLarge the best-effort result is still returned.
// System messages, the latest user message and the newest
// KeepRecent messages are never changed; the messages between that user
// message and the newest ones can be pruned or summarized.
func Prune(ctx context.Context, messages []Message, cfg Config) (Result, error) {
	if err := cfg.Policy.Validate(); err != nil {
		return Result{}, err
	}
	if err := checkStructure(messages); err != nil {
		return Result{}, err
	}
	out := cloneMessages(messages)
	stats := Stats{TokensBefore: EstimateAll(out)}
	total := stats.TokensBefore
	if total > cfg.Policy.Trigger() {
		keep := cfg.KeepRecent
		if keep <= 0 {
			keep = 4
		}
		total = pruneStored(out, keep, cfg.Policy.Target(), total, &stats)
		if total > cfg.Policy.Target() && cfg.Summarizer != nil && cfg.Store != nil {
			var err error
			out, total, err = summarizeOldest(ctx, out, keep, cfg, total, &stats)
			if err != nil {
				return Result{}, err
			}
		}
	}
	if total > cfg.Policy.WindowTokens {
		total = truncateLargest(out, cfg.Policy.WindowTokens, total)
	}
	stats.TokensAfter = total
	if total > cfg.Policy.WindowTokens {
		// The best-effort result is returned too, for callers with their own hard limit.
		return Result{Messages: out, Stats: stats}, fmt.Errorf("%w: about %d tokens for a %d-token window", ErrTooLarge, total, cfg.Policy.WindowTokens)
	}
	return Result{Messages: out, Stats: stats}, nil
}

// protectedFrom returns the index where the never-pruned tail starts. It covers
// the newest keep messages, widened backwards so a tool result is never
// separated from its call. The latest user message is kept by pinnedUser, not
// here: a long run of tool calls after one request must still be prunable.
func protectedFrom(messages []Message, keep int) int {
	start := len(messages) - keep
	if start < 0 {
		start = 0
	}
	for start > 0 && start < len(messages) && messages[start].Role == Tool {
		start--
	}
	return start
}

// pinnedUser returns the index of the latest real user message, or -1. Its text
// is never replaced or summarized, because it holds what the user asked for.
func pinnedUser(messages []Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == User && !messages[i].Summary {
			return i
		}
	}
	return -1
}

// pruneStored runs steps 1 to 3 over the unprotected part and returns the new total.
func pruneStored(msgs []Message, keep, target, total int, stats *Stats) int {
	end := protectedFrom(msgs, keep)
	for step := 1; step <= 3 && total > target; step++ {
		for i := 0; i < end && total > target; i++ {
			m := &msgs[i]
			before := estimateMessage(*m)
			switch {
			case step == 1 && m.Role == Tool && m.ToolName != LoadSkillTool && m.Reload != "" && !pruned(m.Content):
				m.Content = fmt.Sprintf("%s: %d bytes omitted from context. Reload it: %s]", resultMarker, len(m.Content), m.Reload)
				stats.Results++
			case step == 2 && m.Role == Tool && m.ToolName == LoadSkillTool && !pruned(m.Content):
				reload := m.Reload
				if reload == "" {
					reload = "call load_skill again with the same skill_id"
				}
				m.Content = fmt.Sprintf("%s: %d bytes omitted from context. Reload it: %s]", skillMarker, len(m.Content), reload)
				stats.Skills++
			case step == 3 && m.Role == Assistant:
				for j := range m.ToolCalls {
					c := &m.ToolCalls[j]
					if c.Name != LoadSkillTool && len(c.Arguments) > len(ArgumentsPlaceholder) {
						c.Arguments = ArgumentsPlaceholder
						stats.Arguments++
					}
				}
			}
			after := estimateMessage(*m)
			total -= before - after
		}
	}
	return total
}

// pruned reports whether content is already one of this package's placeholders.
func pruned(content string) bool {
	return strings.HasPrefix(content, resultMarker) || strings.HasPrefix(content, skillMarker)
}

// checkStructure verifies that tool calls and tool results pair up exactly:
// each assistant call is followed directly by one result per call ID.
func checkStructure(msgs []Message) error {
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Role {
		case Assistant:
			for _, c := range m.ToolCalls {
				i++
				if c.ID == "" || i >= len(msgs) || msgs[i].Role != Tool || msgs[i].ToolCallID != c.ID {
					return fmt.Errorf("%w: call %q has no matching result", ErrInvalidStructure, c.ID)
				}
			}
		case Tool:
			return fmt.Errorf("%w: result %q has no call", ErrInvalidStructure, m.ToolCallID)
		case System, User:
		default:
			return fmt.Errorf("%w: unknown role %q", ErrInvalidStructure, m.Role)
		}
	}
	return nil
}

// cloneMessages copies messages and their tool calls so the caller's data is never changed.
func cloneMessages(in []Message) []Message {
	out := make([]Message, len(in))
	copy(out, in)
	for i := range out {
		out[i].ToolCalls = append([]ToolCall(nil), in[i].ToolCalls...)
	}
	return out
}

// minTruncated is the least text kept from a message cut by truncateLargest.
const minTruncated = 2048

// cutMarker ends every message cut by truncateLargest.
const cutMarker = "\n[text cut to fit the model's context window; the full text is stored]"

// truncateLargest is the last resort when the context still exceeds the window:
// it cuts the largest tool, assistant or summary text, even in the protected
// tail, until the estimate fits. A marker says text was cut; the stored original
// is untouched. The latest user message and tool calls are never changed. It
// returns the new token estimate.
func truncateLargest(messages []Message, window, total int) int {
	lastUser := -1
	for i, m := range messages {
		if m.Role == User && !m.Summary {
			lastUser = i
		}
	}
	for total > window {
		best, bestLen := -1, minTruncated+len(cutMarker)
		for i, m := range messages {
			if i != lastUser && m.Role != System && len(m.Content) > bestLen {
				best, bestLen = i, len(m.Content)
			}
		}
		if best < 0 {
			break
		}
		excess := (total - window) * bytesPerToken
		keep := bestLen - len(cutMarker) - excess
		if keep < minTruncated {
			keep = minTruncated
		}
		before := estimateMessage(messages[best])
		messages[best].Content = cutAtRune(messages[best].Content, keep) + cutMarker
		total += estimateMessage(messages[best]) - before
	}
	return total
}

// cutAtRune returns at most n bytes of text without splitting a UTF-8 character.
func cutAtRune(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}
