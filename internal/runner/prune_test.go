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
	createWorker(t, ws, 10, 10)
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
