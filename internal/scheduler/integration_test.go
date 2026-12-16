// End-to-end test: a user message wakes the orchestrator, which spawns a
// worker; the pool runs it and its completion wakes the orchestrator again.
package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// workerModel completes every worker at once.
type workerModel struct{}

// Next returns a final answer.
func (workerModel) Next(context.Context, runner.Request) (runner.Turn, error) {
	return runner.Turn{Complete: &runner.Completion{Output: "found it", Summary: "done"}}, nil
}

// noTools rejects every worker tool call.
type noTools struct{}

// Call is never used because the test worker uses no tools.
func (noTools) Call(context.Context, string, string, []byte) (string, error) { return "", nil }

// chatModel spawns one worker, waits, and answers once the completion arrives.
type chatModel struct{}

// Next chooses the step from the visible history.
func (chatModel) Next(_ context.Context, req orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	var spawned, completed bool
	for _, m := range req.Messages {
		spawned = spawned || m.Kind == "call"
		completed = completed || m.Name == "worker_completion"
	}
	switch {
	case completed:
		return orchestrator.ConversationTurn{Answer: "worker finished"}, nil
	case spawned:
		return orchestrator.ConversationTurn{Answer: "worker started"}, nil
	}
	return orchestrator.ConversationTurn{Call: &orchestrator.ConversationCall{
		Name: "spawn", Arguments: []byte(`{"goal":"research","profile":"test"}`)}}, nil
}

// TestUserMessageToCompletionWake runs the whole background flow.
func TestUserMessageToCompletionWake(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "falco.db")
	ws, err := workers.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	run, err := runner.New(ctx, ws, rs, workerModel{}, noTools{}, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var sched *Scheduler
	gateway, err := orchestrator.New(ctx, ws, rs, run, orchestrator.Limits{MaxToolCalls: 20, MaxSeconds: 600},
		orchestrator.WithSpawnNotify(func() { sched.Notify() }))
	if err != nil {
		t.Fatal(err)
	}
	loop, err := orchestrator.NewLoop(ctx, db, gateway, chatModel{}, orchestrator.LoopConfig{
		MaxModelCalls: 10, MaxToolCalls: 5, MaxSeconds: 10, MaxMessages: 100, MaxContextBytes: 32768, LoopThreshold: 3})
	if err != nil {
		t.Fatal(err)
	}
	waker, err := NewWaker(WakerConfig{Conversations: loop, Origin: ws.Origin, Sweep: time.Hour,
		OnError: func(id string, err error) { t.Errorf("waker %s: %v", id, err) }})
	if err != nil {
		t.Fatal(err)
	}
	sched, err = New(Config{Runner: run, Recover: ws.Recover, Poll: time.Hour,
		MaxWorkers: func(context.Context) (int, error) { return 2, nil },
		OnRun:      func(id string, _ error) { waker.WakeWorker(ctx, id) },
		OnError:    func(err error) { t.Errorf("scheduler: %v", err) }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 2)
	go func() { _ = sched.Run(ctx); done <- struct{}{} }()
	go func() { waker.Run(ctx); done <- struct{}{} }()

	conversation, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(conversation), "please research"); err != nil {
		t.Fatal(err)
	}
	waker.Wake(conversation)
	eventually(t, "final answer", func() bool {
		history, err := loop.History(ctx, conversation, 0, 50)
		if err != nil {
			return false
		}
		for _, m := range history {
			if m.Kind == "assistant" && strings.Contains(m.Content, "worker finished") {
				return true
			}
		}
		return false
	})
	cancel()
	<-done
	<-done
}
