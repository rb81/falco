// These tests cover sequential worker batches and their safety boundaries.
package runner

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"falco/internal/results"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

// searchBatch returns distinguishable calls with provider IDs.
func searchBatch() []ToolCall {
	return []ToolCall{
		{ToolCallID: "first", Name: "search", Arguments: []byte(`{"n":1}`)},
		{ToolCallID: "second", Name: "search", Arguments: []byte(`{"n":2}`)},
	}
}

// TestWorkerBatchExecutesInOrder checks ordered effects, paired history and
// that reasoning and partial output are not repeated for each queued call.
func TestWorkerBatchExecutesInOrder(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
	worker := createWorker(t, ws, 3, 10)
	modelCalls, toolCalls := 0, 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		modelCalls++
		if modelCalls == 1 {
			return Turn{Calls: searchBatch(), Partial: "Checking.", Reasoning: "Plan."}, nil
		}
		if len(req.Messages) != 2 || req.Messages[0].ToolCallID != "first" ||
			req.Messages[1].ToolCallID != "second" || req.ToolCallsLeft != 1 {
			t.Fatalf("batch history: %+v", req)
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(_ context.Context, _, _ string, args []byte) (string, error) {
		toolCalls++
		if string(args) != fmt.Sprintf(`{"n":%d}`, toolCalls) {
			t.Fatalf("tool order: %s", args)
		}
		return "result", nil
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil || toolCalls != 2 || modelCalls != 2 {
		t.Fatalf("run: tools=%d models=%d err=%v", toolCalls, modelCalls, err)
	}
	log, err := ws.CallLogs(ctx, worker.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	reasoning := 0
	for _, entry := range log {
		if entry.Kind == workers.LogReasoning {
			reasoning++
		}
	}
	if reasoning != 1 {
		t.Fatalf("reasoning logged %d times", reasoning)
	}
}

// TestWorkerBatchFinishCompletesAfterTools honors a trailing completion without
// another inference, even when the last tool used the entire call budget.
func TestWorkerBatchFinishCompletesAfterTools(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
	worker := createWorker(t, ws, 2, 10)
	modelCalls, toolCalls := 0, 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		modelCalls++
		if modelCalls > 1 {
			t.Fatal("unnecessary inference after trailing completion")
		}
		return Turn{Calls: searchBatch(), Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	r, err := New(ctx, ws, rs, model, toolFunc(func(context.Context, string, string, []byte) (string, error) {
		toolCalls++
		return "result", nil
	}), 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil || toolCalls != 2 {
		t.Fatalf("run: tools=%d err=%v", toolCalls, err)
	}
	finished, err := ws.Get(ctx, worker.ID)
	if err != nil || finished.Status != workers.Completed || finished.Summary != "Done" {
		t.Fatalf("completion: %+v %v", finished, err)
	}
}

// TestWorkerBatchBoundaries discards stale calls and a pre-written completion
// after new guidance, errors, a stop or the tool budget being spent.
func TestWorkerBatchBoundaries(t *testing.T) {
	for _, boundary := range []string{"guidance", "failure", "stop", "budget"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
			budget := 3
			if boundary == "budget" {
				budget = 1
			}
			worker := createWorker(t, ws, budget, 10)
			modelCalls, toolCalls := 0, 0
			model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
				modelCalls++
				if modelCalls == 1 {
					return Turn{Calls: searchBatch(), Complete: &Completion{Output: "stale", Summary: "Stale"}}, nil
				}
				if boundary == "guidance" && (len(req.Messages) != 2 || req.Messages[1].Text != "Change direction") {
					t.Fatalf("missing guidance: %+v", req.Messages)
				}
				if boundary == "failure" && (len(req.Messages) != 1 || !req.Messages[0].Incomplete) {
					t.Fatalf("missing failure: %+v", req.Messages)
				}
				if boundary == "budget" && !req.WrapUp {
					t.Fatal("budget did not trigger wrap-up")
				}
				return Turn{Complete: &Completion{Output: "fresh", Summary: "Fresh"}}, nil
			})
			tools := toolFunc(func(ctx context.Context, id, _ string, _ []byte) (string, error) {
				toolCalls++
				switch boundary {
				case "guidance":
					if _, err := ws.AddGuidance(ctx, id, "Change direction"); err != nil {
						t.Fatal(err)
					}
				case "stop":
					if err := ws.RequestStop(ctx, id); err != nil {
						t.Fatal(err)
					}
				case "failure":
					return "", errors.New("temporary failure")
				}
				return "result", nil
			})
			r, err := New(ctx, ws, rs, model, tools, 1, 3)
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.RunNext(ctx)
			if err != nil && !(boundary == "stop" && errors.Is(err, ErrStopped)) {
				t.Fatal(err)
			}
			if toolCalls != 1 {
				t.Fatalf("stale remainder ran: tools=%d", toolCalls)
			}
			finished, err := ws.Get(ctx, worker.ID)
			if err != nil {
				t.Fatal(err)
			}
			if boundary == "stop" {
				if finished.Status != workers.Stopped || modelCalls != 1 {
					t.Fatalf("stop: %+v models=%d", finished, modelCalls)
				}
			} else if finished.Summary != "Fresh" || modelCalls != 2 {
				t.Fatalf("stale completion used: %+v models=%d", finished, modelCalls)
			}
		})
	}
}

// TestWorkerBatchRejectsBeforeDispatch prevents valid early calls from running
// when a later call is malformed, unauthorized or repeats a provider ID.
func TestWorkerBatchRejectsBeforeDispatch(t *testing.T) {
	for _, mode := range []string{"arguments", "unauthorized", "duplicate", "history"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			ws, rs := stores(t, results.Limits{ChunkBytes: 64, MaxBytes: 1024})
			createWorker(t, ws, 3, 10)
			modelCalls, toolCalls := 0, 0
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				modelCalls++
				batch := searchBatch()
				if mode == "history" && modelCalls == 1 {
					return Turn{Call: &batch[0]}, nil
				}
				switch mode {
				case "arguments":
					batch[1].Arguments = []byte(`[]`)
				case "unauthorized":
					batch[1].Name = "unselected"
				case "duplicate":
					batch[1].ToolCallID = batch[0].ToolCallID
				}
				return Turn{Calls: batch}, nil
			})
			r, err := New(ctx, ws, rs, model, toolFunc(func(context.Context, string, string, []byte) (string, error) {
				toolCalls++
				return "result", nil
			}), 1, 3)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.RunNext(ctx); err == nil {
				t.Fatal("invalid batch accepted")
			}
			want := 0
			if mode == "history" {
				want = 1
			}
			if toolCalls != want {
				t.Fatalf("dispatched %d calls, want %d", toolCalls, want)
			}
		})
	}
}

// TestWorkerBatchReservesProviderIDs keeps local fallback IDs from colliding
// with an explicit provider ID later in the same batch.
func TestWorkerBatchReservesProviderIDs(t *testing.T) {
	batch := searchBatch()
	batch[0].ToolCallID = ""
	batch[1].ToolCallID = "falco-worker-call-1"
	turns, err := expandCallBatch(Turn{Calls: batch}, []string{"search"}, nil, 0)
	if err != nil || len(turns) != 2 || turns[0].Call.ToolCallID != "falco-worker-call-1-local-1" ||
		turns[1].Call.ToolCallID != "falco-worker-call-1" {
		t.Fatalf("IDs: %+v %v", turns, err)
	}
}

// TestWorkerBatchRechecksApproval denies a later call when approval is revoked
// after the earlier call, and does not use a pre-written completion.
func TestWorkerBatchRechecksApproval(t *testing.T) {
	ctx := context.Background()
	executions := 0
	ws, rs, _, d, association := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		executions++
		return "result", nil
	})
	if err := d.Approve(association.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	worker := createWorker(t, ws, 3, 10)
	modelCalls, attempts := 0, 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		modelCalls++
		if modelCalls == 1 {
			return Turn{Calls: searchBatch(), Complete: &Completion{Output: "stale", Summary: "Stale"}}, nil
		}
		if len(req.Messages) != 2 || !req.Messages[1].Incomplete {
			t.Fatalf("denied call missing: %+v", req.Messages)
		}
		return Turn{Complete: &Completion{Output: "fresh", Summary: "Fresh"}}, nil
	})
	tools := toolFunc(func(ctx context.Context, id, name string, args []byte) (string, error) {
		attempts++
		text, err := d.Call(ctx, id, name, args)
		if attempts == 1 {
			d.Revoke(association.Binding.Tool)
		}
		return text, err
	})
	r, err := New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil || executions != 1 || attempts != 2 || modelCalls != 2 {
		t.Fatalf("approval checks: executions=%d attempts=%d models=%d err=%v", executions, attempts, modelCalls, err)
	}
	finished, err := ws.Get(ctx, worker.ID)
	if err != nil || finished.Summary != "Fresh" {
		t.Fatalf("stale completion: %+v %v", finished, err)
	}
}

// TestWorkerBatchDeliversNewSkills replans before continuing a batch whose
// first operation loaded instructions the model has not yet received.
func TestWorkerBatchDeliversNewSkills(t *testing.T) {
	ctx := context.Background()
	executions := 0
	ws, rs, ss, d, association := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		executions++
		return "result", nil
	})
	if err := d.Approve(association.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	createWorker(t, ws, 3, 10)
	modelCalls := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		modelCalls++
		if modelCalls == 1 {
			batch := searchBatch()
			batch[0].Name, batch[0].Arguments = LoadSkillTool, []byte(`{"skill_id":"research"}`)
			return Turn{Calls: batch}, nil
		}
		if len(req.Messages) != 1 || len(req.Skills) != 1 || req.Skills[0].Core.Text != "trusted core" {
			t.Fatalf("new skill not delivered: %+v", req)
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "Done"}}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{association}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil || executions != 0 || modelCalls != 2 {
		t.Fatalf("stale batch after load: executions=%d models=%d err=%v", executions, modelCalls, err)
	}
}
