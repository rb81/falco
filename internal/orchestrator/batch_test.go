// These tests cover ordered batches, per-call limits and interruption safety.
package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/toolcallid"
)

// listBatch makes two distinct calls with provider IDs for loop tests.
func listBatch() []ConversationCall {
	return []ConversationCall{
		{ToolCallID: "first", Name: "list", Arguments: []byte(`{"limit":1}`)},
		{ToolCallID: "second", Name: "list", Arguments: []byte(`{"limit":2}`)},
	}
}

// TestLoopBatchExecutesInOrder keeps durable call/result pairs and does not
// spend another model call between operations.
func TestLoopBatchExecutesInOrder(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Calls: listBatch(), Narration: "Checking."}, nil
		}
		if len(req.Messages) != 6 || req.Messages[1].Content != "Checking." {
			t.Fatalf("batch history: %+v", req.Messages)
		}
		for i, id := range []string{"first", "second"} {
			call, result := req.Messages[2+i*2], req.Messages[3+i*2]
			if call.Kind != "call" || result.Kind != "tool" || call.ToolCallID != id || result.ToolCallID != id {
				t.Fatalf("unpaired call %d: %+v %+v", i, call, result)
			}
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" || calls != 2 {
		t.Fatalf("run: %q %d %v", answer, calls, err)
	}
}

// TestLoopBatchRejectsBeforeDispatch checks an invalid later call cannot allow
// the first operation to run, including collisions with older calls.
func TestLoopBatchRejectsBeforeDispatch(t *testing.T) {
	for _, mode := range []string{"arguments", "duplicate", "history"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			turns := 0
			model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
				turns++
				if mode == "history" && turns == 1 {
					call := listBatch()[0]
					return ConversationTurn{Call: &call}, nil
				}
				batch := listBatch()
				switch mode {
				case "arguments":
					batch[1].Arguments = []byte(`[]`)
				case "duplicate":
					batch[1].ToolCallID = batch[0].ToolCallID
				}
				return ConversationTurn{Calls: batch}, nil
			})
			loop, db, id := loopFixture(t, model, loopConfig())
			if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
				t.Fatal(err)
			}
			if _, err := loop.Run(ctx, id); err == nil || (mode == "history" && !errors.Is(err, toolcallid.ErrCollision)) {
				t.Fatalf("invalid batch: %v", err)
			}
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM conversation_turns WHERE conversation_id=? AND kind='call'`, id).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 0
			if mode == "history" {
				want = 1
			}
			if count != want {
				t.Fatalf("dispatched %d calls, want %d", count, want)
			}
		})
	}
}

// TestLoopBatchHonorsToolBudget stops before dispatching calls beyond the limit.
func TestLoopBatchHonorsToolBudget(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxToolCalls = 1
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Calls: listBatch()}, nil
	}), config)
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}

	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrRunSpent) {
		t.Fatalf("tool budget: %v", err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 3 || history[1].ToolCallID != "first" || history[2].Kind != "tool" {
		t.Fatalf("partial batch history: %+v %v", history, err)
	}
}

// TestLoopBatchDropsStaleRemainder asks the model again after an interruption
// or a failed operation, rather than executing the next pre-written action.
func TestLoopBatchDropsStaleRemainder(t *testing.T) {
	for _, mode := range []string{"interruption", "failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			modelCalls := 0
			var interrupt func()
			model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
				modelCalls++
				if modelCalls == 1 {
					batch := listBatch()
					if mode == "interruption" {
						interrupt()
					} else {
						batch[0].Arguments = []byte(`{"unknown":true}`)
					}
					return ConversationTurn{Calls: batch}, nil
				}
				if mode == "interruption" {
					if len(req.Messages) != 2 || req.Messages[1].Content != "new direction" {
						t.Fatalf("interrupted history: %+v", req.Messages)
					}
				} else if len(req.Messages) != 3 || req.Messages[2].Kind != "tool" {
					t.Fatalf("failed operation history: %+v", req.Messages)
				}
				return ConversationTurn{Answer: "fresh"}, nil
			})
			loop, db, id := loopFixture(t, model, loopConfig())
			interrupt = func() {
				if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "new direction"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
				t.Fatal(err)
			}
			if answer, err := loop.Run(ctx, id); err != nil || answer != "fresh" || modelCalls != 2 {
				t.Fatalf("run: %q %d %v", answer, modelCalls, err)
			}
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM conversation_turns WHERE conversation_id=? AND tool_call_id='second'`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("stale remainder persisted: count=%d err=%v", count, err)
			}
		})
	}
}

// TestLoopBatchCountsOnlyActualInference spends model budget on Next calls,
// not on additional operations from the same model response.
func TestLoopBatchCountsOnlyActualInference(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxModelCalls = 1
	modelCalls := 0
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		modelCalls++
		return ConversationTurn{Calls: listBatch()}, nil
	}), config)
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrRunSpent) {
		t.Fatalf("model budget: %v", err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 5 || history[3].ToolCallID != "second" || modelCalls != 1 {
		t.Fatalf("model budget charged per tool: %+v models=%d err=%v", history, modelCalls, err)
	}
}

// TestLoopGuidesOnceAfterOutputLimit checks that a cut-off reply gets one
// retry carrying a retry note, and that a second cut-off ends the run with advice.
func TestLoopGuidesOnceAfterOutputLimit(t *testing.T) {
	ctx := context.Background()
	var retryNotes []string
	cutTwice := false
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		retryNotes = append(retryNotes, req.RetryNote)
		if cutTwice || len(retryNotes) == 1 {
			return ConversationTurn{}, ErrOutputLimit
		}
		return ConversationTurn{Answer: "short"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "short" ||
		len(retryNotes) != 2 || retryNotes[0] != "" || retryNotes[1] != outputLimitRetryNote {
		t.Fatalf("answer %q err %v retry notes %q", answer, err, retryNotes)
	}
	cutTwice, retryNotes = true, nil
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "again"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err == nil || !strings.Contains(err.Error(), "output limit twice") || len(retryNotes) != 2 {
		t.Fatalf("second cut-off: %v retry notes %q", err, retryNotes)
	}
}
