// These tests exercise durable worker notifications through the conversation loop.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// TestWorkerHandoffBindsAndDelivers verifies core-selected routing and untrusted model input.
func TestWorkerHandoffBindsAndDelivers(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		switch calls {
		case 1:
			return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(`{"goal":"research","profile":"test"}`)}}, nil
		case 2:
			return ConversationTurn{Answer: "Queued."}, nil
		default:
			last := req.Messages[len(req.Messages)-1]
			var data struct {
				WorkerID string  `json:"worker_id"`
				Status   string  `json:"status"`
				Summary  string  `json:"summary"`
				Output   *string `json:"output"`
			}
			if last.Kind != "worker_completion" || json.Unmarshal([]byte(last.Content), &data) != nil ||
				data.WorkerID == "" || data.Status != "completed" || data.Summary != "summary" || data.Output == nil || *data.Output != "answer" {
				t.Fatalf("unexpected notification: %#v", last)
			}
			return ConversationTurn{Answer: "Received."}, nil
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	other, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	created, err := loop.gateway.workers.List(ctx, 0, 10)
	if err != nil || len(created) != 1 {
		t.Fatalf("created workers: %#v %v", created, err)
	}
	worker := created[0]
	if _, err := loop.gateway.workers.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := loop.gateway.results.Save(ctx, results.Input{TaskID: worker.ID, Text: "answer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.gateway.workers.Finish(ctx, worker.ID, workers.Completed, "", "summary", saved.ID); err != nil {
		t.Fatal(err)
	}
	if pending, err := inbox.Pending(ctx, db, inbox.Conversation(other), 0, 10); err != nil || len(pending) != 0 {
		t.Fatalf("wrong conversation received notification: %#v %v", pending, err)
	}
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loop, err = NewLoop(ctx, reopened, loop.gateway, model, loopConfig())
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Received." {
		t.Fatalf("delivery: %q %v", answer, err)
	}
	history, err := inbox.History(ctx, reopened, inbox.Conversation(id), 0, 10)
	if err != nil || len(history) != 2 || !history[1].Delivered {
		t.Fatalf("inbox history: %#v %v", history, err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, id, "spawn", []byte(fmt.Sprintf(
		`{"goal":"x","profile":"x","conversation_id":%q}`, other))); err == nil {
		t.Fatal("model supplied a conversation ID")
	}
}

// TestHandoffTerminalStates covers stop, failure, limits, restart requeue and reference output.
func TestHandoffTerminalStates(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	for _, tc := range []struct {
		name   string
		status workers.Status
		reason workers.Reason
	}{
		{"stop", workers.Stopped, ""},
		{"failure", workers.Failed, workers.ExecutionError},
		{"limit", workers.LimitReached, workers.ToolLimit},
		{"recovery", workers.Queued, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := loop.gateway.workers.CreateForConversation(ctx, definition(), id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "stop" {
				err = loop.gateway.workers.RequestStop(ctx, w.ID)
			} else {
				if _, err = loop.gateway.workers.ClaimNext(ctx); err != nil {
					t.Fatal(err)
				}
				if tc.name == "recovery" {
					_, err = loop.gateway.workers.Recover(ctx)
				} else {
					result, saveErr := loop.gateway.results.Save(ctx, results.Input{TaskID: w.ID, Text: strings.Repeat("x", 300), Incomplete: true})
					if saveErr != nil {
						t.Fatal(saveErr)
					}
					err = loop.gateway.workers.Finish(ctx, w.ID, tc.status, tc.reason, "partial", result.ID)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
			if err != nil || len(pending) == 0 {
				t.Fatalf("pending: %#v %v", pending, err)
			}
			var got struct {
				WorkerID   string         `json:"worker_id"`
				Status     workers.Status `json:"status"`
				Reason     workers.Reason `json:"reason"`
				ResultID   string         `json:"result_id"`
				Output     *string        `json:"output"`
				Incomplete bool           `json:"incomplete"`
			}
			if err := json.Unmarshal([]byte(pending[len(pending)-1].Content), &got); err != nil || got.WorkerID != w.ID || got.Status != tc.status || got.Reason != tc.reason {
				t.Fatalf("handoff: %#v %v", got, err)
			}
			if tc.name == "failure" || tc.name == "limit" {
				if got.ResultID == "" || got.Output != nil || !got.Incomplete {
					t.Fatalf("partial result reference: %#v", got)
				}
			}
		})
	}
}

// TestHandoffCapacityAndRollback keeps a full inbox bounded and retries after import.
func TestHandoffCapacityAndRollback(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxMessages = 1100
	var sawCompletion bool
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		for _, message := range req.Messages {
			sawCompletion = sawCompletion || message.Kind == "worker_completion"
		}
		return ConversationTurn{Answer: "ok"}, nil
	}), config)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<1000)
		INSERT INTO inbox_messages(conversation_id, content, created_at) SELECT ?, 'x', '2026-01-01T00:00:00Z' FROM n`, id); err != nil {
		t.Fatal(err)
	}
	w, err := loop.gateway.workers.CreateForConversation(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_handoff BEFORE INSERT ON worker_handoffs BEGIN SELECT RAISE(FAIL, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	if err := loop.gateway.workers.RequestStop(ctx, w.ID); err == nil {
		t.Fatal("stop succeeded without durable handoff")
	}
	stored, err := loop.gateway.workers.Get(ctx, w.ID)
	if err != nil || stored.Status != workers.Queued {
		t.Fatalf("terminal transition did not roll back: %#v %v", stored, err)
	}
	if _, err := db.Exec(`DROP TRIGGER reject_handoff`); err != nil {
		t.Fatal(err)
	}
	if err := loop.gateway.workers.RequestStop(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	var pending, queued int
	if err := db.QueryRow(`SELECT count(*) FROM worker_handoffs WHERE inbox_id IS NULL`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("outbox pending: %d %v", pending, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM inbox_messages WHERE conversation_id=? AND delivered=0`, id).Scan(&queued); err != nil || queued != 1000 {
		t.Fatalf("inbox bound: %d %v", queued, err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	// Worker completions no longer interrupt an in-progress run: the first run
	// frees inbox capacity and flushes the handoff, and a follow-up run (started
	// by the waker in production) imports it.
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !sawCompletion {
		t.Fatal("pending handoff was not imported after capacity became available")
	}
	if err := db.QueryRow(`SELECT count(*) FROM worker_handoffs WHERE inbox_id IS NULL`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("outbox not drained: %d %v", pending, err)
	}
	if err := loop.gateway.workers.RequestStop(ctx, w.ID); !errors.Is(err, workers.ErrConflict) {
		t.Fatalf("duplicate stop: %v", err)
	}
}

// TestRunnerCompletionNotifies exercises the real runner with injected doubles.
func TestRunnerCompletionNotifies(t *testing.T) {
	ctx := context.Background()
	gateway, run, ws, _ := setup(t, modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
		return runner.Turn{Complete: &runner.Completion{Output: "result", Summary: "done"}}, nil
	}), toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool")
	}), results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}

	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	w, err := gateway.spawn(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 || !strings.Contains(pending[0].Content, w.ID) {
		t.Fatalf("runner handoff: %#v %v", pending, err)
	}
}

// TestHandoffEncodedBounds falls back to a reference for heavily escaped output.
func TestHandoffEncodedBounds(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	w, err := loop.gateway.workers.CreateForConversation(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.gateway.workers.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	// A single chunk can still exceed the inbox limit after JSON escaping.
	path, err := loop.gateway.results.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := results.Open(ctx, path, results.Limits{ChunkBytes: 4096, MaxBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	saved, err := store.Save(ctx, results.Input{TaskID: w.ID, Text: strings.Repeat("\x01", 1500)})
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.gateway.workers.Finish(ctx, w.ID, workers.Completed, "", strings.Repeat("界", 800), saved.ID); err != nil {
		t.Fatal(err)
	}
	messages, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(messages) != 1 || len(messages[0].Content) > 8192 {
		t.Fatalf("bounded message: %#v %v", messages, err)
	}
	var data struct {
		Summary          string  `json:"summary"`
		SummaryTruncated bool    `json:"summary_truncated"`
		ResultID         string  `json:"result_id"`
		Output           *string `json:"output"`
	}
	if err := json.Unmarshal([]byte(messages[0].Content), &data); err != nil || !data.SummaryTruncated ||
		len(data.Summary) > 1024 || data.ResultID != saved.ID || data.Output != nil {
		t.Fatalf("reference payload: %#v %v", data, err)
	}
}

// TestRunnerFailureNotifies ensures execution failures report a durable outcome.
func TestRunnerFailureNotifies(t *testing.T) {
	ctx := context.Background()
	gateway, run, ws, _ := setup(t, modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
		return runner.Turn{Partial: "partial"}, errors.New("model failed")
	}), toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool")
	}), results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	w, err := gateway.spawn(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.RunNext(ctx); err == nil {
		t.Fatal("expected worker error")
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("failure handoff: %#v %v", pending, err)
	}
	var data struct {
		WorkerID   string `json:"worker_id"`
		Status     string `json:"status"`
		Reason     string `json:"reason"`
		Incomplete bool   `json:"incomplete"`
	}
	if err := json.Unmarshal([]byte(pending[0].Content), &data); err != nil ||
		data.WorkerID != w.ID || data.Status != "failed" || data.Reason != "execution_error" || !data.Incomplete {
		t.Fatalf("failure payload: %#v %v", data, err)
	}
}

// TestResumeLimitedWorker checks that the agent can queue a limit-hit worker
// again with more room, and cannot resume one that is still running.
func TestResumeLimitedWorker(t *testing.T) {
	ctx := context.Background()
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	w, err := loop.gateway.workers.CreateForConversation(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.gateway.workers.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.gateway.Resume(ctx, w.ID, 0, 0); !errors.Is(err, errRejected) {
		t.Fatalf("running worker resumed: %v", err)
	}
	if err := loop.gateway.workers.Finish(ctx, w.ID, workers.LimitReached, workers.ToolLimit, "partial", ""); err != nil {
		t.Fatal(err)
	}
	got, err := loop.gateway.Resume(ctx, w.ID, 1, 1)
	if err != nil || got.Status != workers.Queued || got.Definition.MaxToolCalls <= w.Definition.MaxToolCalls {
		t.Fatalf("resume: %#v %v", got, err)
	}
}

// TestEventIsMarkedAndNotRewindable checks an event reaches the model as an
// "event" message (not a user message), stays marked in the history, and can
// never be rewound or retried as if the user had typed it.
func TestEventIsMarkedAndNotRewindable(t *testing.T) {
	ctx := context.Background()
	var seen ConversationMessage
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		seen = req.Messages[len(req.Messages)-1]
		return ConversationTurn{Answer: "\u00a0\r\n\tNO_REPLY\u2003"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.SendEvent(ctx, db, id, "A new message arrived."); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != NoReply {
		t.Fatalf("quiet answer: %q, %v", answer, err)
	}
	if seen.Kind != "event" || seen.InboxID < 1 {
		t.Fatalf("the model saw %#v", seen)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || history[0].Kind != "event" || history[1].Kind != "assistant" || history[1].Content != NoReply {
		t.Fatalf("history: %#v %v", history, err)
	}
	if _, err := loop.Rewind(ctx, id, history[0].ID); !errors.Is(err, ErrNotRewindable) {
		t.Fatalf("rewinding an event: %v", err)
	}
}
