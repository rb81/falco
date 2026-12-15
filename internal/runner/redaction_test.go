// This file tests trusted redaction through the runner's actual persistence paths.
package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

// originWorker creates a worker whose terminal result also persists an inbox handoff.
func originWorker(t *testing.T, ws *workers.Store) workers.Worker {
	t.Helper()
	ctx := context.Background()
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conversation, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := ws.CreateForConversation(ctx, workers.Definition{
		Goal: "Research", Instructions: "Find facts", Model: "test",
		Tools: []string{"search"}, MaxToolCalls: 3, MaxSeconds: 10,
	}, conversation)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

// knownRedactor builds a snapshot of synthetic values for protected-run tests.
func knownRedactor(t *testing.T, values ...string) *redact.Redactor {
	t.Helper()
	r, err := redact.New(values)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// persistedText reads every result chunk, including unlinked tool and final writes.
func persistedText(t *testing.T, rs *results.Store) (string, int) {
	t.Helper()
	ctx := context.Background()
	path, err := rs.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM results").Scan(&count); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT content FROM result_chunks ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var text strings.Builder
	for rows.Next() {
		var chunk string
		if err := rows.Scan(&chunk); err != nil {
			t.Fatal(err)
		}
		text.WriteString(chunk)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return text.String(), count
}

// TestProtectedOutputWrites covers large tool text, chunk seams, final output and summary.
func TestProtectedOutputWrites(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 8000, MaxBytes: results.DefaultMaxBytes})
	worker := originWorker(t, ws)
	const secret = "synthetic-credential"
	toolText := strings.Repeat("x", redact.MaxTextBytes-5) + secret + " tool"
	turns := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		if turns == 1 {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		}
		if len(req.Messages) != 1 || req.Messages[0].ResultID == "" || len(req.Messages[0].Text) > maxInlineBytes+300 || strings.Contains(req.Messages[0].Text, secret) {
			t.Fatalf("large tool history: %#v", req.Messages)
		}
		return Turn{Complete: &Completion{Output: "final " + secret, Summary: "summary " + secret}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return toolText, nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, secret)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, worker.ID)
	text, count := persistedText(t, rs)
	if got.Status != workers.Completed || got.Summary != "summary "+redact.Marker ||
		count != 2 || strings.Contains(text, secret) || strings.Count(text, redact.Marker) != 2 {
		t.Fatalf("unsafe persistence: status=%s summary=%q count=%d", got.Status, got.Summary, count)
	}
	matches, err := rs.Search(ctx, secret, 0, 10)
	if err != nil || len(matches) != 0 {
		t.Fatalf("secret in search index: %v", err)
	}
	path, _ := ws.DatabasePath(ctx)
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"worker_handoffs", "inbox_messages"} {
		var content string
		if err := db.QueryRowContext(ctx, "SELECT content FROM "+table).Scan(&content); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(content, secret) || !strings.Contains(content, "summary "+redact.Marker) ||
			!strings.Contains(content, "final "+redact.Marker) {
			t.Fatalf("unsafe handoff in %s", table)
		}
	}
}

// TestProtectedPartialSeams checks error and cancellation output assembled across turns.
func TestProtectedPartialSeams(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancel"}[cancelRun], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ws, rs := stores(t, results.Limits{ChunkBytes: 8, MaxBytes: 1024})
			worker := createWorker(t, ws, 3, 10)
			turns := 0
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				turns++
				if turns == 1 {
					return Turn{Partial: "synthetic-", Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
				}
				if cancelRun {
					cancel()
				}
				return Turn{Partial: "credential"}, errors.New("synthetic-credential")
			})
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
			r, err := New(ctx, ws, rs, model, tools, 1, 3,
				WithRedactor(knownRedactor(t, "synthetic-credential", "Execution did not complete.", workers.InterruptedSummary)))
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			wantErr := ErrExecution
			if cancelRun {
				wantErr = context.Canceled
			}
			if !errors.Is(err, wantErr) || strings.Contains(err.Error(), "synthetic-credential") {
				t.Fatalf("unsafe reporting: %v", err)
			}
			got, _ := ws.Get(context.Background(), worker.ID)
			text, count := persistedText(t, rs)
			if got.Status != workers.Failed || got.Summary != redact.Marker || text != redact.Marker || count != 2 {
				t.Fatalf("partial persistence: %#v text=%q count=%d", got, text, count)
			}
		})
	}
}

// TestProtectedRedactionFailure checks that unsafe inputs never reach a result write.
func TestProtectedRedactionFailure(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		turn   Turn
		tool   string
	}{
		{"tool marker collision", "RED", Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, "RED"},
		{"summary marker collision", "RED", Turn{Complete: &Completion{Output: "plain", Summary: "RED"}}, ""},
		{"final oversized", "needle", Turn{Complete: &Completion{Output: strings.Repeat("x", maxOutputBytes-3) + "needle", Summary: "done"}}, ""},
		{"tool oversized", "needle", Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, strings.Repeat("x", maxOutputBytes-3) + "needle"},
		{"partial oversized", "needle", Turn{Partial: strings.Repeat("x", maxHistoryBytes-3) + "needle", Complete: &Completion{Output: "done", Summary: "done"}}, ""},
		{"summary expansion", "x", Turn{Complete: &Completion{Output: "done", Summary: strings.Repeat("x ", maxSummaryBytes/2)}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 8, MaxBytes: 1024})
			worker := createWorker(t, ws, 3, 10)
			model := modelFunc(func(context.Context, Request) (Turn, error) { return tt.turn, nil })
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return tt.tool, nil })
			r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, tt.secret)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.RunNext(ctx); !errors.Is(err, ErrRedaction) {
				t.Fatalf("expected redaction failure, got %v", err)
			}
			got, _ := ws.Get(ctx, worker.ID)
			text, count := persistedText(t, rs)
			if got.Status != workers.Failed || got.Reason != workers.ExecutionError || got.ResultID != "" ||
				got.Summary != "" || text != "" || count != 0 {
				t.Fatalf("failure wrote content: %#v count=%d", got, count)
			}
		})
	}
}

// TestProtectedStorageTruncation matches before a storage ceiling cuts a secret.
func TestProtectedStorageTruncation(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 8, MaxBytes: 16})
	worker := createWorker(t, ws, 3, 10)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: strings.Repeat("a", 13) + "needle", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, "needle")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, worker.ID)
	text, _ := persistedText(t, rs)
	info, _ := rs.Info(ctx, got.ResultID)
	if got.Status != workers.LimitReached || got.Reason != workers.OutputLimit || !info.Truncated ||
		!info.Incomplete || text != strings.Repeat("a", 13)+"[RE" {
		t.Fatalf("storage truncated before matching: %#v text=%q", got, text)
	}
}

// TestProtectedToolFailureAndStop protects returned tool text even on cancellation.
func TestProtectedToolFailureAndStop(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool error", true: "stop"}[stop], func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
			worker := originWorker(t, ws)
			calls := 0
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				calls++
				return Turn{Partial: "synthetic-credential", Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, calls))}}, nil
			})
			var r *Runner
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
				if stop {
					if err := r.Stop(ctx, worker.ID); err != nil {
						t.Fatal(err)
					}
				}
				return "synthetic-credential tool", errors.New("synthetic-credential")
			})
			var err error
			r, err = New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, "synthetic-credential")))
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			wantStatus, wantErr := workers.Failed, ErrExecution
			if stop {
				wantStatus, wantErr = workers.Stopped, ErrStopped
			}
			if !errors.Is(err, wantErr) {
				t.Fatal(err)
			}
			got, _ := ws.Get(ctx, worker.ID)
			text, count := persistedText(t, rs)
			// Failures before the last are shown to the model, so they leave more rows.
			exact := stop && count == 2 && text == redact.Marker+" tool"+redact.Marker
			if got.Status != wantStatus || (stop && !exact) || (!stop && (count < 2 || strings.Contains(text, "synthetic-credential"))) {
				t.Fatalf("unsafe tool failure persistence: %#v count=%d", got, count)
			}
		})
	}
}

// TestProtectedCancellationCannotHideRedactionFailure withholds unsafe cancelled tool text.
func TestProtectedCancellationCannotHideRedactionFailure(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	worker := originWorker(t, ws)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Partial: "plain", Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
	})
	var r *Runner
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		if err := r.Stop(ctx, worker.ID); err != nil {
			t.Fatal(err)
		}
		return "RED", context.Canceled
	})
	var err error
	r, err = New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, "RED")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrRedaction) {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, worker.ID)
	if _, count := persistedText(t, rs); count != 0 || got.Status != workers.Failed || got.ResultID != "" {
		t.Fatalf("cancellation bypassed redaction failure: %#v count=%d", got, count)
	}
}

// TestProtectedStopConflictRewrite keeps both result writes redacted during a late stop.
func TestProtectedStopConflictRewrite(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	worker := originWorker(t, ws)
	model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 3, WithRedactor(knownRedactor(t, "synthetic-credential")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ws.RequestStop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.finish(ctx, worker.ID, outcome{
		status: workers.Completed, output: "synthetic-credential", summary: "synthetic-credential",
	}); !errors.Is(err, ErrStopped) {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, worker.ID)
	if text, count := persistedText(t, rs); got.Status != workers.Stopped || count != 2 || text != redact.Marker+redact.Marker {
		t.Fatalf("unsafe stop rewrite: %#v count=%d", got, count)
	}
}

// TestProtectedSkillsConstructor forwards trusted protection to the actual runner.
func TestProtectedSkillsConstructor(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		return "synthetic-credential", nil
	})
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	createWorker(t, ws, 3, 10)
	turns := 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		turns++
		if turns == 1 {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "synthetic-credential", Summary: "done"}}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 3,
		WithRedactor(knownRedactor(t, "synthetic-credential")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if text, count := persistedText(t, rs); count != 2 || text != redact.Marker+redact.Marker {
		t.Fatalf("skill constructor bypassed protection: count=%d", count)
	}
}

// TestRedactorConfiguration rejects missing protection and preserves legacy construction.
func TestRedactorConfiguration(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 128})
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "synthetic-credential", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	for _, options := range [][]Option{{WithRedactor(nil)}, {WithRedactor(knownRedactor(t)), WithRedactor(knownRedactor(t))}} {
		if _, err := New(ctx, ws, rs, model, tools, 1, 3, options...); err == nil {
			t.Fatal("invalid redactor configuration accepted")
		}
	}
	createWorker(t, ws, 3, 10)
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if text, _ := persistedText(t, rs); text != "synthetic-credential" {
		t.Fatal("legacy construction changed")
	}
}
