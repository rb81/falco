// Tests for worker execution with deterministic model and tool doubles.
package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"falco/internal/results"
	"falco/internal/toolcallid"
	"falco/internal/workers"
)

// modelFunc makes a function usable as a model in tests.
type modelFunc func(context.Context, Request) (Turn, error)

// Next delegates to the test model.
func (f modelFunc) Next(ctx context.Context, req Request) (Turn, error) {
	return f(ctx, req)
}

// toolFunc makes a function usable as a tool dispatcher in tests.
type toolFunc func(context.Context, string, string, []byte) (string, error)

// Call delegates to the test tool dispatcher.
func (f toolFunc) Call(ctx context.Context, workerID, name string, args []byte) (string, error) {
	return f(ctx, workerID, name, args)
}

// stores creates worker and result stores over one temporary database.
func stores(t *testing.T, limits results.Limits) (*workers.Store, *results.Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runner.db")
	ws, err := workers.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	rs, err := results.Open(context.Background(), path, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rs.Close() })
	return ws, rs
}

// createWorker queues a worker using the requested tool-call and time limits.
func createWorker(t *testing.T, store *workers.Store, calls, seconds int) workers.Worker {
	t.Helper()
	worker, err := store.Create(context.Background(), workers.Definition{
		Goal: "Research", Instructions: "Find facts", Model: "test",
		Tools: []string{"search"}, MaxToolCalls: calls, MaxSeconds: seconds,
	})
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

// TestCompletionAndGuidance persists output and applies guidance after a tool call.
func TestCompletionAndGuidance(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 8, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	if _, err := ws.AddGuidance(ctx, worker.ID, "First"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	model := modelFunc(func(ctx context.Context, req Request) (Turn, error) {
		calls++
		if calls == 1 {
			if len(req.Messages) != 1 || req.Messages[0].Text != "First" {
				t.Fatalf("initial guidance: %#v", req.Messages)
			}
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{"q":"test"}`)}}, nil
		}
		if len(req.Messages) != 3 || req.Messages[1].Kind != "tool" || req.Messages[2].Text != "After" {
			t.Fatalf("tool result and later guidance: %#v", req.Messages)
		}
		message := req.Messages[1]
		if message.Text == "" || message.ChunkCount <= 1 || message.ResultID == "" || message.Arguments != `{"q":"test"}` {
			t.Fatalf("multi-chunk result must carry its text: %#v", message)
		}
		info, err := rs.Info(ctx, message.ResultID)
		if err != nil || info.Tool != "search" || info.TaskID != worker.ID {
			t.Fatalf("tool provenance: %#v, %v", info, err)
		}
		return Turn{Complete: &Completion{Output: "Final result", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(ctx context.Context, workerID, name string, args []byte) (string, error) {
		if workerID != worker.ID || name != "search" || string(args) != `{"q":"test"}` {
			t.Fatalf("tool call %s %s %s", workerID, name, args)
		}
		args[0] = 'x'
		if _, err := ws.AddGuidance(ctx, worker.ID, "After"); err != nil {
			t.Fatal(err)
		}
		return "A large search result", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.RunNext(ctx)
	if err != nil || id != worker.ID {
		t.Fatalf("run: %s, %v", id, err)
	}
	finished, err := ws.Get(ctx, id)
	if err != nil || finished.Status != workers.Completed || finished.Summary != "Done" {
		t.Fatalf("completion: %#v, %v", finished, err)
	}
	chunks, err := rs.Read(ctx, finished.ResultID, 1, 10)
	if err != nil || len(chunks) != 2 || chunks[0].Text+chunks[1].Text != "Final result" {
		t.Fatalf("final output: %#v, %v", chunks, err)
	}
}

// TestToolCallIDSurvivesRunnerHistory checks provider and local IDs in later model input.
func TestToolCallIDSurvivesRunnerHistory(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 256})
	createWorker(t, ws, 3, 10)
	turns := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		switch turns {
		case 1:
			return Turn{Call: &ToolCall{ToolCallID: "falco-worker-call-2", Name: "search", Arguments: []byte(`{"n":1}`)}}, nil
		case 2:
			if len(req.Messages) != 1 || req.Messages[0].ToolCallID != "falco-worker-call-2" {
				t.Fatalf("provider ID missing from worker history: %#v", req.Messages)
			}
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{"n":2}`)}}, nil
		default:
			if len(req.Messages) != 2 || req.Messages[0].ToolCallID != "falco-worker-call-2" ||
				req.Messages[1].ToolCallID != "falco-worker-call-2-local-1" {
				t.Fatalf("call IDs were not unique across worker turns: %#v", req.Messages)
			}
			return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
		}
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "result", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestRunnerRejectsRepeatedProviderIDBeforeDispatch avoids an ambiguous next request.
func TestRunnerRejectsRepeatedProviderIDBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 128})
	createWorker(t, ws, 3, 10)
	turns, calls := 0, 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		turns++
		return Turn{Call: &ToolCall{ToolCallID: "same-provider-id", Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, turns))}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		calls++
		return "result", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, toolcallid.ErrCollision) || calls != 1 {
		t.Fatalf("repeated provider ID was dispatched: calls=%d err=%v", calls, err)
	}
}

// TestRunnerHistoryLimitCountsBothProtocolIDCopies matches serialized request size.
func TestRunnerHistoryLimitCountsBothProtocolIDCopies(t *testing.T) {
	ctx := context.Background()
	raiseInlineCap(t)
	const callCount = 8
	const nonIDBytesPerMessage = len("search") + len(`{"i":1}`) + 32
	ws, rs := stores(t, results.Limits{ChunkBytes: 64 << 10, MaxBytes: 1 << 20})
	worker := createWorker(t, ws, callCount, 30)
	definitionBytes := len(worker.Definition.Goal) + len(worker.Definition.Instructions)
	textTotal := maxHistoryBytes - definitionBytes - callCount*(nonIDBytesPerMessage+256) - 500
	baseText, extraBytes := textTotal/callCount, textTotal%callCount
	turns := 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		turns++
		if turns > callCount {
			return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
		}
		callID := fmt.Sprintf("%d%s", turns, strings.Repeat("x", 255))
		return Turn{Call: &ToolCall{
			ToolCallID: callID, Name: "search", Arguments: []byte(fmt.Sprintf(`{"i":%d}`, turns)),
		}}, nil
	})
	calls := 0
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		calls++
		size := baseText
		if calls <= extraBytes {
			size++
		}
		return strings.Repeat("r", size), nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) || calls != callCount {
		t.Fatalf("paired-ID history limit: calls=%d err=%v", calls, err)
	}
	worker, err = ws.Get(ctx, worker.ID)
	if err != nil || worker.Status != workers.LimitReached || worker.Reason != workers.ContextLimit {
		t.Fatalf("worker limit outcome: %#v, %v", worker, err)
	}
}

// TestRunnerContextBudgetIncludesWorkerDefinition matches codec budget at its boundary.
func TestRunnerContextBudgetIncludesWorkerDefinition(t *testing.T) {
	raiseInlineCap(t)
	const callCount = 9
	const nonIDBytesPerMessage = len("search") + len(`{"i":1}`) + 32 + 2*len("p1")
	for _, overLimit := range []int{0, 1} {
		t.Run(fmt.Sprintf("over_%d", overLimit), func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 64 << 10, MaxBytes: 1 << 20})
			worker := createWorker(t, ws, callCount, 30)
			definitionBytes := len(worker.Definition.Goal) + len(worker.Definition.Instructions)
			textTotal := maxHistoryBytes - definitionBytes + overLimit - callCount*nonIDBytesPerMessage
			baseText, extraBytes := textTotal/callCount, textTotal%callCount
			turns := 0
			model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
				turns++
				if turns > callCount {
					return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
				}
				return Turn{Call: &ToolCall{
					ToolCallID: fmt.Sprintf("p%d", turns),
					Name:       "search",
					Arguments:  []byte(fmt.Sprintf(`{"i":%d}`, turns)),
				}}, nil
			})
			calls := 0
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
				calls++
				size := baseText
				if calls <= extraBytes {
					size++
				}
				return strings.Repeat("r", size), nil
			})
			r, err := New(ctx, ws, rs, model, tools, 1, 100)
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			current, getErr := ws.Get(ctx, worker.ID)
			if overLimit == 0 {
				if err != nil || getErr != nil || current.Status != workers.Completed || calls != callCount ||
					turns != callCount+1 {
					t.Fatalf("exact context boundary: calls=%d turns=%d worker=%#v err=%v readErr=%v",
						calls, turns, current, err, getErr)
				}
				return
			}
			if !errors.Is(err, ErrLimited) || getErr != nil || current.Status != workers.LimitReached ||
				current.Reason != workers.ContextLimit || calls != callCount || turns != callCount {
				t.Fatalf("definition bytes were not included: calls=%d turns=%d worker=%#v err=%v readErr=%v",
					calls, turns, current, err, getErr)
			}
		})
	}
}

// TestRunnerRejectsInvalidToolCallIDBeforeDispatch rejects malformed model metadata.
func TestRunnerRejectsInvalidToolCallIDBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 128})
	worker := createWorker(t, ws, 1, 10)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Call: &ToolCall{ToolCallID: "bad\nid", Name: "search", Arguments: []byte(`{}`)}}, nil
	})
	calls := 0
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		calls++
		return "unexpected", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err == nil || calls != 0 {
		t.Fatalf("invalid ID dispatched: calls=%d err=%v", calls, err)
	}
	if current, err := ws.Get(ctx, worker.ID); err != nil || current.Status != workers.Failed {
		t.Fatalf("worker state: %#v, %v", current, err)
	}
}

// TestDenialAndLoopLimits verifies scoped calls and bounded repeated actions.
func TestDenialAndLoopLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		toolName    string
		limit       int
		alternate   bool
		wantCalls   int
		wantStatus  workers.Status
		wantReason  workers.Reason
		wantLimited bool
	}{
		{"unauthorized", "delete", 5, false, 0, workers.Failed, workers.ExecutionError, false},
		{"loop", "search", 5, false, 2, workers.LimitReached, workers.LoopGuard, true},
		{"tool limit", "search", 1, true, 1, workers.LimitReached, workers.ToolLimit, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
			worker := createWorker(t, ws, tc.limit, 10)
			turns, calls := 0, 0
			model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
				turns++
				if tc.name == "unauthorized" {
					req.Definition.Tools[0] = "delete"
				}
				args := `{"b":2,"a":1}`
				if tc.alternate && turns > 1 {
					args = `{"a":2}`
				} else if turns%2 == 0 {
					args = `{ "a":1, "b":2 }`
				}
				return Turn{Partial: "p", Call: &ToolCall{Name: tc.toolName, Arguments: []byte(args)}}, nil
			})
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
				calls++
				return "result", nil
			})
			r, err := New(ctx, ws, rs, model, tools, 1, 3)
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			if err == nil || errors.Is(err, ErrLimited) != tc.wantLimited || calls != tc.wantCalls {
				t.Fatalf("error %v, calls %d", err, calls)
			}
			got, err := ws.Get(ctx, worker.ID)
			if err != nil || got.Status != tc.wantStatus || got.Reason != tc.wantReason {
				t.Fatalf("worker: %#v, %v", got, err)
			}
			partial, err := rs.Info(ctx, got.ResultID)
			if err != nil || !partial.Incomplete {
				t.Fatalf("partial output: %#v, %v", partial, err)
			}
		})
	}
}

// TestSpentBudgetGetsToollessWrapUp checks the last turn offers no tools and
// that a valid answer is kept instead of ending the worker with nothing.
func TestSpentBudgetGetsToollessWrapUp(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 256})
	worker := createWorker(t, ws, 2, 10)
	turns, calls := 0, 0
	var left []int
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		left = append(left, req.ToolCallsLeft)
		if req.WrapUp {
			return Turn{Complete: &Completion{Output: "best answer", Summary: "answered"}}, nil
		}
		return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"q":%d}`, turns))}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		calls++
		return "result", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := ws.Get(ctx, worker.ID)
	if err != nil || got.Status != workers.Completed || got.Summary != "answered" || calls != 2 || turns != 3 ||
		left[0] != 2 || left[2] != 0 {
		t.Fatalf("worker %#v calls=%d turns=%d left=%v err=%v", got, calls, turns, left, err)
	}
}

// TestTimeRunningOut checks when a worker is asked to wrap up for lack of time.
func TestTimeRunningOut(t *testing.T) {
	if timeRunningOut(context.Background(), 600) {
		t.Fatal("no deadline should never run out")
	}
	soon, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !timeRunningOut(soon, 600) {
		t.Fatal("five seconds left of a long budget should wrap up")
	}
	later, cancel2 := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel2()
	if timeRunningOut(later, 600) {
		t.Fatal("five minutes left should not wrap up")
	}
}

// TestCancelledModelCallIsAnInterruption checks that a shutdown during a model
// call is reported as an interruption with a clear summary, not a model failure.
func TestCancelledModelCallIsAnInterruption(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 256})
	worker := createWorker(t, ws, 3, 10)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		cancel()
		return Turn{}, errors.New("call cancelled")
	})
	r, err := New(ctx, ws, rs, model, toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }), 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.RunNext(ctx)
	got, _ := ws.Get(context.Background(), worker.ID)
	if errors.Is(err, ErrExecution) || got.Status != workers.Failed || got.Reason != workers.Interrupted || got.Summary != workers.InterruptedSummary {
		t.Fatalf("worker %#v err=%v", got, err)
	}
}

// TestToolFailureKeepsPartialOutput preserves tool data without persisting errors.
func TestToolFailureKeepsPartialOutput(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	n := 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		n++
		return Turn{Partial: "Some progress", Call: &ToolCall{Name: "search", Arguments: []byte(fmt.Sprintf(`{"n":%d}`, n))}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "partial evidence", errors.New("test failure")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err == nil {
		t.Fatal("tool failure not reported")
	}
	failed, err := ws.Get(ctx, worker.ID)
	if err != nil || failed.Status != workers.Failed {
		t.Fatalf("failed worker: %#v, %v", failed, err)
	}
	found, err := rs.Search(ctx, "evidence", 0, 10)
	if err != nil || len(found) < 1 {
		t.Fatalf("partial tool output: %#v, %v", found, err)
	}
	info, err := rs.Info(ctx, found[0].ResultID)
	if err != nil || !info.Incomplete {
		t.Fatalf("tool output state: %#v, %v", info, err)
	}
}

// TestToolFailureIsReportedToTheModel checks that one failing tool call does
// not end the worker: the model is told and can finish with another answer.
func TestToolFailureIsReportedToTheModel(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
	worker := createWorker(t, ws, 5, 10)
	var seen string
	n := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		n++
		if n == 1 {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		}
		for _, m := range req.Messages {
			if m.Kind == "tool" {
				seen = m.Text
			}
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("rate limited")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, worker.ID)
	if got.Status != workers.Completed || !strings.Contains(seen, "rate limited") {
		t.Fatalf("status %s, model saw %q", got.Status, seen)
	}
}

// TestOutputLimitReportsIncomplete ensures truncation cannot be reported as success.
func TestOutputLimitReportsIncomplete(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 8, MaxBytes: 16})
	worker := createWorker(t, ws, 3, 10)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: strings.Repeat("x", 32), Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) {
		t.Fatalf("output limit: %v", err)
	}
	limited, err := ws.Get(ctx, worker.ID)
	if err != nil || limited.Status != workers.LimitReached || limited.Reason != workers.OutputLimit {
		t.Fatalf("limited worker: %#v, %v", limited, err)
	}
	output, err := rs.Info(ctx, limited.ResultID)
	if err != nil || !output.Truncated || !output.Incomplete {
		t.Fatalf("limited output: %#v, %v", output, err)
	}
}

// TestStopWaitsForUncooperativeCalls prevents falsely reporting an active call stopped.
func TestStopWaitsForUncooperativeCalls(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	started, release := make(chan struct{}), make(chan struct{})
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		close(started)
		<-release
		return Turn{Complete: &Completion{Output: "late", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.RunNext(ctx); done <- err }()
	<-started
	if err := r.Stop(ctx, worker.ID); err != nil {
		close(release)
		t.Fatal(err)
	}
	stillRunning, err := ws.Get(ctx, worker.ID)
	if err != nil || stillRunning.Status != workers.Running {
		close(release)
		t.Fatalf("uncooperative call reported stopped: %#v, %v", stillRunning, err)
	}
	select {
	case err := <-done:
		close(release)
		t.Fatalf("runner returned before call stopped: %v", err)
	default:
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrStopped) {
		t.Fatalf("stop result: %v", err)
	}
	stopped, err := ws.Get(ctx, worker.ID)
	if err != nil || stopped.Status != workers.Stopped {
		t.Fatalf("stopped worker: %#v, %v", stopped, err)
	}
}

// TestConcurrencyLimitLeavesWorkQueued verifies slots are acquired before claims.
func TestConcurrencyLimitLeavesWorkQueued(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	createWorker(t, ws, 3, 10)
	second := createWorker(t, ws, 3, 10)
	started, release := make(chan struct{}), make(chan struct{})
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		close(started)
		<-release
		return Turn{Complete: &Completion{Output: "Done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", fmt.Errorf("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.RunNext(ctx); done <- err }()
	<-started
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := r.RunNext(short); !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		<-done
		t.Fatalf("second run: %v", err)
	}
	queued, err := ws.Get(ctx, second.ID)
	if err != nil || queued.Status != workers.Queued {
		close(release)
		<-done
		t.Fatalf("second worker claimed: %#v, %v", queued, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first run: %v", err)
	}
}

// TestDeadlineStoresPartialResult ensures cooperative calls stop at the time limit.
func TestDeadlineStoresPartialResult(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 1)
	model := modelFunc(func(ctx context.Context, _ Request) (Turn, error) {
		<-ctx.Done()
		return Turn{Partial: "unfinished"}, ctx.Err()
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) {
		t.Fatalf("time limit: %v", err)
	}
	limited, err := ws.Get(ctx, worker.ID)
	if err != nil || limited.Status != workers.LimitReached || limited.Reason != workers.TimeLimit {
		t.Fatalf("limited worker: %#v, %v", limited, err)
	}
	output, err := rs.Info(ctx, limited.ResultID)
	if err != nil || !output.Incomplete {
		t.Fatalf("partial output: %#v, %v", output, err)
	}
	chunks, err := rs.Read(ctx, output.ID, 1, 1)
	if err != nil || len(chunks) != 1 || chunks[0].Text != "unfinished" {
		t.Fatalf("partial content: %#v, %v", chunks, err)
	}
}

// TestCooperativeStopCancelsCall checks that stop reaches a context-aware model.
func TestCooperativeStopCancelsCall(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	if _, err := ws.AddGuidance(ctx, worker.ID, "Keep pending"); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	model := modelFunc(func(ctx context.Context, _ Request) (Turn, error) {
		close(started)
		<-ctx.Done()
		return Turn{}, ctx.Err()
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.RunNext(ctx); done <- err }()
	<-started
	if err := r.Stop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrStopped) {
		t.Fatalf("stop result: %v", err)
	}
	stopped, err := ws.Get(ctx, worker.ID)
	if err != nil || stopped.Status != workers.Stopped || stopped.Summary == "" {
		t.Fatalf("stopped worker: %#v, %v", stopped, err)
	}
	pending, err := ws.PendingGuidance(ctx, worker.ID, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("cancelled guidance: %#v, %v", pending, err)
	}
}

// TestCanonicalArgumentsRejectsNonObjects protects the tool dispatch boundary.
func TestCanonicalArgumentsRejectsNonObjects(t *testing.T) {
	for _, invalid := range []string{"", "null", "[]", `{"x":1} {}`, `{"x":`} {
		if _, err := canonicalArgs([]byte(invalid)); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	a, err := canonicalArgs([]byte(`{"nested":{"b":2,"a":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalArgs([]byte(`{ "nested": { "a":1, "b":2 } }`))
	if err != nil || string(a) != string(b) {
		t.Fatalf("canonical arguments differ: %s %s, %v", a, b, err)
	}
}

// TestContextLimitKeepsExcessGuidance stops before silently discarding messages.
func TestContextLimitKeepsExcessGuidance(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	for i := 0; i < 65; i++ {
		if _, err := ws.AddGuidance(ctx, worker.ID, strings.Repeat("x", 8192)); err != nil {
			t.Fatal(err)
		}
	}
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		t.Fatal("model called after context limit")
		return Turn{}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) {
		t.Fatalf("context limit: %v", err)
	}
	limited, err := ws.Get(ctx, worker.ID)
	if err != nil || limited.Status != workers.LimitReached || limited.Reason != workers.ContextLimit {
		t.Fatalf("limited worker: %#v, %v", limited, err)
	}
	pending, err := ws.PendingGuidance(ctx, worker.ID, 100)
	if err != nil || len(pending) != 65 {
		t.Fatalf("excess guidance was lost: %d, %v", len(pending), err)
	}
}

// TestGuidancePagingAppliesAllMessages confirms that batching preserves order.
func TestGuidancePagingAppliesAllMessages(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	for i := 0; i < 101; i++ {
		if _, err := ws.AddGuidance(ctx, worker.ID, fmt.Sprintf("message-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		if len(req.Messages) != 101 || req.Messages[100].Text != "message-100" {
			t.Fatalf("guidance batch: %#v", req.Messages)
		}
		return Turn{Complete: &Completion{Output: "Done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := ws.PendingGuidance(ctx, worker.ID, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("guidance remained pending: %#v, %v", pending, err)
	}
}

// TestProgressLimitMarksUpstreamTruncation records content cut before storage.
func TestProgressLimitMarksUpstreamTruncation(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 8000, MaxBytes: 1 << 20})
	worker := createWorker(t, ws, 3, 10)
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Partial: strings.Repeat("x", maxHistoryBytes+1), Complete: &Completion{Output: "Done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); !errors.Is(err, ErrLimited) {
		t.Fatalf("progress limit: %v", err)
	}
	limited, err := ws.Get(ctx, worker.ID)
	if err != nil || limited.Reason != workers.OutputLimit {
		t.Fatalf("limited worker: %#v, %v", limited, err)
	}
	output, err := rs.Info(ctx, limited.ResultID)
	if err != nil || !output.Truncated || !output.Incomplete || output.Bytes != maxHistoryBytes {
		t.Fatalf("truncated output: %#v, %v", output, err)
	}
}

// TestStopDuringToolPreservesEvidence saves returned partial tool output.
func TestStopDuringToolPreservesEvidence(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	started := make(chan struct{})
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
	})
	tools := toolFunc(func(ctx context.Context, _, _ string, _ []byte) (string, error) {
		close(started)
		<-ctx.Done()
		return "partial evidence", ctx.Err()
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.RunNext(ctx); done <- err }()
	<-started
	if err := r.Stop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrStopped) {
		t.Fatalf("stop result: %v", err)
	}
	found, err := rs.Search(ctx, "evidence", 0, 10)
	if err != nil || len(found) != 1 {
		t.Fatalf("partial evidence: %#v, %v", found, err)
	}
	info, err := rs.Info(ctx, found[0].ResultID)
	if err != nil || !info.Incomplete {
		t.Fatalf("partial tool output: %#v, %v", info, err)
	}
}

// TestMismatchedStoresAreRejected prevents claiming work with separate databases.
func TestMismatchedStoresAreRejected(t *testing.T) {
	ctx := context.Background()
	ws, _ := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	other, err := results.Open(ctx, filepath.Join(t.TempDir(), "other.db"), results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "Done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	if _, err := New(ctx, ws, other, model, tools, 1, 3); err == nil {
		t.Fatal("mismatched stores were accepted")
	}
	queued, err := ws.Get(ctx, worker.ID)
	if err != nil || queued.Status != workers.Queued {
		t.Fatalf("worker changed after rejected configuration: %#v, %v", queued, err)
	}
	memoryWorkers, err := workers.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = memoryWorkers.Close() })
	memoryResults, err := results.Open(ctx, ":memory:", results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = memoryResults.Close() })
	if _, err := New(ctx, memoryWorkers, memoryResults, model, tools, 1, 3); err == nil {
		t.Fatal("independent memory stores were accepted")
	}
}

// TestInvalidTurnLeavesGuidancePending prevents losing guidance on malformed replies.
func TestInvalidTurnLeavesGuidancePending(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker := createWorker(t, ws, 3, 10)
	if _, err := ws.AddGuidance(ctx, worker.ID, "Important"); err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected call")
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err == nil {
		t.Fatal("invalid turn accepted")
	}
	pending, err := ws.PendingGuidance(ctx, worker.ID, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("guidance was acknowledged: %#v, %v", pending, err)
	}
}

// TestInlineTextCutsOnlyHugeResults checks that normal results reach the worker
// whole and a huge one is cut on a character boundary with a note.
func TestInlineTextCutsOnlyHugeResults(t *testing.T) {
	small := strings.Repeat("a", 30000)
	if inlineText(small, "r1") != small {
		t.Fatal("a 30 KB result must be shown whole")
	}
	huge := strings.Repeat("é", maxInlineBytes)
	out := inlineText(huge, "r1")
	if !strings.Contains(out, "bytes are shown here") || !utf8.ValidString(out) || len(out) > maxInlineBytes+300 {
		t.Fatalf("huge result: %d bytes", len(out))
	}
}

// raiseInlineCap lets a test put 64 KiB results fully into worker history, so
// it can check the history byte budget at its exact boundary.
func raiseInlineCap(t *testing.T) {
	t.Helper()
	old := maxInlineBytes
	maxInlineBytes = 64 << 10
	t.Cleanup(func() { maxInlineBytes = old })
}

// TestPendingStopTurnsTerminalOutcomeIntoStopped checks that a stop request
// committed while the worker ran wins over a completed or limit-reached
// outcome the executor brings back: the worker records stopped with its output
// kept as progress, and the runner reports the stop. A failed outcome stays a
// failure record, with the stop request surviving on it.
func TestPendingStopTurnsTerminalOutcomeIntoStopped(t *testing.T) {
	for _, tc := range []struct {
		status    workers.Status
		reason    workers.Reason
		results   int
		wantState workers.Status
		wantStop  bool
	}{
		{workers.Completed, "", 2, workers.Stopped, true},
		{workers.LimitReached, workers.ToolLimit, 1, workers.Stopped, true},
		{workers.Failed, workers.ExecutionError, 1, workers.Failed, false},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 32, MaxBytes: 1024})
			worker := originWorker(t, ws)
			if _, err := ws.ClaimNext(ctx); err != nil {
				t.Fatal(err)
			}
			if err := ws.RequestStop(ctx, worker.ID); err != nil {
				t.Fatal(err)
			}
			model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
			tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
			r, err := New(ctx, ws, rs, model, tools, 1, 3)
			if err != nil {
				t.Fatal(err)
			}
			err = r.finish(ctx, worker.ID, outcome{status: tc.status, reason: tc.reason, output: "safe", summary: "done"})
			if errors.Is(err, ErrStopped) != tc.wantStop {
				t.Fatalf("finish stop reporting: %v", err)
			}
			got, err := ws.Get(ctx, worker.ID)
			if err != nil || got.Status != tc.wantState || !got.StopRequested || got.ResultID == "" {
				t.Fatalf("finished worker: %#v, %v", got, err)
			}
			if text, count := persistedText(t, rs); count != tc.results || !strings.Contains(text, "safe") {
				t.Fatalf("finished output: count=%d text=%q", count, text)
			}
		})
	}
}
