// Tests for the runner's use of shared context pruning.
package runner

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"falco/internal/ctxprune"
	"falco/internal/results"
)

// TestPruningReplacesOldResultsWithReload checks the model view, not stored history.
func TestPruningReplacesOldResultsWithReload(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 4096, MaxBytes: 1 << 16})
	// A high tool-call budget keeps the dynamic KeepRecent raise (which
	// applies when the budget is nearly spent) from interfering with this
	// test's explicit KeepRecent: 2.
	createWorker(t, ws, 100, 10)
	turns := 0
	var last Request
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		last = req
		if turns <= 6 {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, turns))}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return strings.Repeat("r", 900), nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetPruning(ctxprune.Config{
		Policy:     ctxprune.Policy{WindowTokens: 1500, TriggerPercent: 80, TargetPercent: 60},
		KeepRecent: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if len(last.Messages) != 6 {
		t.Fatalf("message count changed: %d", len(last.Messages))
	}
	first, newest := last.Messages[0], last.Messages[5]
	if !strings.HasPrefix(first.Text, "[pruned tool result") || !strings.Contains(first.Text, first.ResultID) ||
		first.ToolCallID == "" || first.Arguments != `{"n":1}` {
		t.Fatalf("old result not replaced: %+v", first)
	}
	if newest.Text != strings.Repeat("r", 900) {
		t.Fatal("newest result was pruned")
	}
}

// TestSetPruningRejectsInvalidPolicy checks configuration validation.
func TestSetPruningRejectsInvalidPolicy(t *testing.T) {
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 256})
	r, err := New(context.Background(), ws, rs, modelFunc(nil), toolFunc(nil), 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetPruning(ctxprune.Config{}); err == nil {
		t.Fatal("empty policy accepted")
	}
}

// TestLongRunOutlivesFixedHistoryCeiling checks that pruning compacts the
// worker's history, so a run whose tool output adds up to far more than the
// fixed 512 KiB ceiling still completes, and its history stays small.
func TestLongRunOutlivesFixedHistoryCeiling(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 4096, MaxBytes: 1 << 16})
	createWorker(t, ws, 200, 60)
	const calls, size = 120, 8000
	turns, biggest := 0, 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		total := 0
		for _, m := range req.Messages {
			total += messageSize(m)
		}
		biggest = max(biggest, total)
		if turns <= calls {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, turns))}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return strings.Repeat("r", size), nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetPruning(ctxprune.Config{Policy: ctxprune.Policy{WindowTokens: 20000, TriggerPercent: 80, TargetPercent: 60}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if turns != calls+1 {
		t.Fatalf("worker stopped early after %d turns", turns)
	}
	if biggest > 20000*3 {
		t.Fatalf("history grew to %d bytes, past the model window", biggest)
	}
}

// memSummaries is an in-memory summary store for tests.
type memSummaries struct{ byKey map[string]ctxprune.Summary }

func (m *memSummaries) Lookup(_ context.Context, key string) (ctxprune.Summary, bool, error) {
	s, ok := m.byKey[key]
	return s, ok, nil
}

func (m *memSummaries) Save(_ context.Context, s ctxprune.Summary) (ctxprune.Summary, error) {
	s.ID = int64(len(m.byKey) + 1)
	m.byKey[s.Key] = s
	return s, nil
}

// notesSummarizer returns fixed notes.
type notesSummarizer struct{}

func (notesSummarizer) Summarize(context.Context, []ctxprune.Message) (string, error) {
	return "notes so far", nil
}

// TestLongRunKeepsSummariesInHistory checks that when placeholders alone do not
// fit the window, old messages become a stored summary that stays in the
// history, so the message count stays bounded across a long run.
func TestLongRunKeepsSummariesInHistory(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 4096, MaxBytes: 1 << 16})
	createWorker(t, ws, 300, 60)
	const calls = 250
	turns, summaries, longest := 0, 0, 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		longest = max(longest, len(req.Messages))
		n := 0
		for _, m := range req.Messages {
			if m.Summary {
				n++
			}
		}
		summaries = max(summaries, n)
		if turns <= calls {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, turns))}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return strings.Repeat("r", 3000), nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetPruning(ctxprune.Config{
		Policy:     ctxprune.Policy{WindowTokens: 3000, TriggerPercent: 80, TargetPercent: 60},
		Summarizer: notesSummarizer{}, Store: &memSummaries{byKey: map[string]ctxprune.Summary{}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if turns != calls+1 || summaries == 0 || longest > 80 {
		t.Fatalf("turns %d, summaries %d, longest history %d", turns, summaries, longest)
	}
}
