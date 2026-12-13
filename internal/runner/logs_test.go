// These tests verify worker call-log recording and secret redaction during execution.
package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/workers"
)

// TestRunnerCallLogsAndRedaction verifies tool calls, results, reasoning, errors and redaction.
func TestRunnerCallLogsAndRedaction(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
	w, err := ws.Create(ctx, workers.Definition{
		Goal: "test logs", Model: "m", Tools: []string{"search"}, MaxToolCalls: 4, MaxSeconds: 30,
	})
	if err != nil {
		t.Fatal(err)
	}

	const secret = "log-secret-token"
	step := 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		step++
		if step == 1 {
			return Turn{
				Reasoning: "considering " + secret,
				Call:      &ToolCall{Name: "search", Arguments: []byte(`{"q":"` + secret + `"}`)},
			}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "completed"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "ok", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, secret)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatalf("RunNext failed: %v", err)
	}

	logs, err := ws.CallLogs(ctx, w.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 3 ||
		logs[0].Kind != workers.LogReasoning ||
		logs[1].Kind != workers.LogToolCall ||
		logs[2].Kind != workers.LogToolResult {
		t.Fatalf("unexpected logs: %+v", logs)
	}
	for _, entry := range logs {
		if strings.Contains(entry.Detail, secret) {
			t.Fatalf("secret leaked into worker call log: %+v", entry)
		}
	}

	// Verify model errors are also logged with redaction.
	w2, err := ws.Create(ctx, workers.Definition{
		Goal: "test model err", Model: "m", Tools: []string{"search"}, MaxToolCalls: 4, MaxSeconds: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	errModel := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{}, errors.New("upstream rejected " + secret)
	})
	r2, err := New(ctx, ws, rs, errModel, tools, 1, 3, WithRedactor(knownRedactor(t, secret)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r2.RunNext(ctx); !errors.Is(err, ErrExecution) {
		t.Fatalf("expected ErrExecution, got %v", err)
	}
	logs2, err := ws.CallLogs(ctx, w2.ID, 0, 10)
	if err != nil || len(logs2) != 1 || logs2[0].Kind != workers.LogModelError ||
		strings.Contains(logs2[0].Detail, secret) || !strings.Contains(logs2[0].Detail, "[REDACTED]") {
		t.Fatalf("unexpected error log: %+v (%v)", logs2, err)
	}
}

// TestRunnerRedactorSourceRotation verifies a rotated snapshot applies without rebuilding the runner
// and that a cleared snapshot fails closed.
func TestRunnerRedactorSourceRotation(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
	const first, second = "first-secret-value", "second-secret-value"
	current := knownRedactor(t, first)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: first + " " + second, Summary: "ok"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "ok", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactorSource(func() *redact.Redactor { return current }))
	if err != nil {
		t.Fatal(err)
	}
	run := func() (string, error) {
		w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 2, MaxSeconds: 30})
		if err != nil {
			t.Fatal(err)
		}
		_, runErr := r.RunNext(ctx)
		text, _ := persistedText(t, rs)
		_ = w
		return text, runErr
	}
	current = knownRedactor(t, first, second)
	text, err := run()
	if err != nil || strings.Contains(text, first) || strings.Contains(text, second) {
		t.Fatalf("rotated secrets not redacted: %q %v", text, err)
	}
	current = nil
	if _, err := run(); !errors.Is(err, ErrRedaction) {
		t.Fatalf("expected fail-closed ErrRedaction, got %v", err)
	}
}
