// Tests for durable worker lifecycle, guidance and restart recovery.
package workers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"falco/internal/results"
)

// definition returns a valid worker definition for tests.
func definition(goal string) Definition {
	return Definition{Goal: goal, Instructions: "Investigate", Model: "worker", Tools: []string{"search"}, MaxToolCalls: 20, MaxSeconds: 600}
}

// TestLifecycleAndGuidance checks ordered delivery and safe stop states.
func TestLifecycleAndGuidance(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	worker, err := store.Create(ctx, definition("Research"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.AddGuidance(ctx, worker.ID, "First")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.AddGuidance(ctx, worker.ID, "Second")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AcknowledgeGuidance(ctx, worker.ID, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued worker acknowledged guidance: %v", err)
	}
	claimed, err := store.ClaimNext(ctx)
	if err != nil || claimed.ID != worker.ID || claimed.Status != Running {
		t.Fatalf("claim: %#v, %v", claimed, err)
	}
	if err := store.AcknowledgeGuidance(ctx, worker.ID, second); !errors.Is(err, ErrConflict) {
		t.Fatalf("out-of-order guidance accepted: %v", err)
	}
	if err := store.AcknowledgeGuidance(ctx, worker.ID, first); err != nil {
		t.Fatal(err)
	}
	if err := store.AcknowledgeGuidance(ctx, worker.ID, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("guidance acknowledged twice: %v", err)
	}
	pending, err := store.PendingGuidance(ctx, worker.ID, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != second {
		t.Fatalf("pending guidance: %#v, %v", pending, err)
	}
	if err := store.Finish(ctx, worker.ID, Stopped, "", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stopped without a request: %v", err)
	}
	if err := store.RequestStop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	stopping, err := store.Get(ctx, worker.ID)
	if err != nil || stopping.Status != Running || !stopping.StopRequested {
		t.Fatalf("running worker falsely reported stopped: %#v, %v", stopping, err)
	}
	if err := store.Finish(ctx, worker.ID, Stopped, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddGuidance(ctx, worker.ID, "too late"); !errors.Is(err, ErrConflict) {
		t.Fatalf("guidance accepted for stopped worker: %v", err)
	}
	events, err := store.Events(ctx, worker.ID, 0, 10)
	if err != nil || len(events) != 4 || events[3].Status != Stopped {
		t.Fatalf("events: %#v, %v", events, err)
	}
	if _, err := store.ClaimNext(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("empty queue: %v", err)
	}
}

// TestCompletionRequiresOwnResult rejects missing or unrelated worker output.
func TestCompletionRequiresOwnResult(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	outputs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outputs.Close() })
	worker, err := store.Create(ctx, definition("Research"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := outputs.Save(ctx, results.Input{TaskID: "different", Text: "unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, worker.ID, Completed, "", "Done", other.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("unrelated result accepted: %v", err)
	}
	partial, err := outputs.Save(ctx, results.Input{TaskID: worker.ID, Text: "partial", Incomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, worker.ID, Completed, "", "Done", partial.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("incomplete result marked complete: %v", err)
	}
	output, err := outputs.Save(ctx, results.Input{TaskID: worker.ID, Text: "research result"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, worker.ID, Completed, "", "", output.ID); err == nil {
		t.Fatal("completion without summary accepted")
	}
	if err := store.Finish(ctx, worker.ID, Completed, "", "Done", output.ID); err != nil {
		t.Fatal(err)
	}
	finished, err := store.Get(ctx, worker.ID)
	if err != nil || finished.Status != Completed || finished.ResultID != output.ID || finished.Summary != "Done" {
		t.Fatalf("finished worker: %#v, %v", finished, err)
	}
	if err := store.Finish(ctx, worker.ID, Failed, ExecutionError, "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("terminal worker changed: %v", err)
	}
	stopping, err := store.Create(ctx, definition("Stop race"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := outputs.Save(ctx, results.Input{TaskID: stopping.ID, Text: "output"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RequestStop(ctx, stopping.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, stopping.ID, Completed, "", "Done", result.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("completion ignored a stop request: %v", err)
	}
}

// TestRecoverPreservesQueueAndGuidance requeues running workers with a progress note and leaves queued ones alone.
func TestRecoverPreservesQueueAndGuidance(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	running, err := store.Create(ctx, definition("First"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	queued, err := store.Create(ctx, definition("Second"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddGuidance(ctx, queued.ID, "Keep this"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	count, err := store.Recover(ctx)
	if err != nil || count != 1 {
		t.Fatalf("recovery: %d, %v", count, err)
	}
	if count, err := store.Recover(ctx); err != nil || count != 0 {
		t.Fatalf("repeated recovery: %d, %v", count, err)
	}
	resumed, err := store.Get(ctx, running.ID)
	if err != nil || resumed.Status != Queued || resumed.Summary != ResumedSummary {
		t.Fatalf("interrupted worker: %#v, %v", resumed, err)
	}
	note, err := store.PendingGuidance(ctx, running.ID, 10)
	if err != nil || len(note) != 1 || !strings.Contains(note[0].Content, "restarted") {
		t.Fatalf("progress note: %#v, %v", note, err)
	}
	first, err := store.ClaimNext(ctx)
	if err != nil || first.ID != running.ID {
		t.Fatalf("resumed worker should go first: %#v, %v", first, err)
	}
	claimed, err := store.ClaimNext(ctx)
	if err != nil || claimed.ID != queued.ID {
		t.Fatalf("queued worker lost: %#v, %v", claimed, err)
	}
	pending, err := store.PendingGuidance(ctx, queued.ID, 10)
	if err != nil || len(pending) != 1 || pending[0].Content != "Keep this" {
		t.Fatalf("queued guidance lost: %#v, %v", pending, err)
	}
}

// TestConcurrentClaims gives each queued worker to at most one executor.
func TestConcurrentClaims(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	const total = 20
	for i := 0; i < total; i++ {
		if _, err := first.Create(ctx, definition(fmt.Sprintf("Task %d", i))); err != nil {
			t.Fatal(err)
		}
	}
	ids := make(chan string, total)
	failures := make(chan error, 4)
	var wg sync.WaitGroup
	for _, store := range []*Store{first, first, second, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				worker, err := store.ClaimNext(ctx)
				if errors.Is(err, ErrQueueEmpty) {
					return
				}
				if err != nil {
					failures <- err
					return
				}
				ids <- worker.ID
			}
		}()
	}
	wg.Wait()
	close(ids)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatalf("worker %s claimed twice", id)
		}
		seen[id] = true
	}
	if len(seen) != total {
		t.Fatalf("claimed %d workers, want %d", len(seen), total)
	}
}

// TestInvalidDefinitionsAndQueuedStop checks input and state boundaries.
func TestInvalidDefinitionsAndQueuedStop(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	bad := definition("")
	if _, err := store.Create(ctx, bad); err == nil {
		t.Fatal("empty goal accepted")
	}
	bad = definition("valid")
	bad.Tools = []string{"search", "search"}
	if _, err := store.Create(ctx, bad); err == nil {
		t.Fatal("duplicate tools accepted")
	}
	worker, err := store.Create(ctx, definition("valid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RequestStop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	stopped, err := store.Get(ctx, worker.ID)
	if err != nil || stopped.Status != Stopped {
		t.Fatalf("queued stop: %#v, %v", stopped, err)
	}
	if _, err := store.ClaimNext(ctx); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("stopped worker remained queued: %v", err)
	}
}

// TestLimitedWorkerLinksPartialResult preserves the incomplete output and reason.
func TestLimitedWorkerLinksPartialResult(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	outputs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outputs.Close() })
	worker, err := store.Create(ctx, definition("Research"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	partial, err := outputs.Save(ctx, results.Input{TaskID: worker.ID, Text: "partial", Incomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, worker.ID, LimitReached, ToolLimit, "Incomplete", partial.ID); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Get(ctx, worker.ID)
	if err != nil || stored.Status != LimitReached || stored.Reason != ToolLimit || stored.ResultID != partial.ID {
		t.Fatalf("limited worker: %#v, %v", stored, err)
	}
	events, err := store.Events(ctx, worker.ID, 0, 2)
	if err != nil || len(events) != 2 {
		t.Fatalf("first event page: %#v, %v", events, err)
	}
	next, err := store.Events(ctx, worker.ID, events[1].ID, 2)
	if err != nil || len(next) != 1 || next[0].Detail != string(ToolLimit) {
		t.Fatalf("second event page: %#v, %v", next, err)
	}
}

// TestResumeOnlyLimitedOrInterrupted checks that a limit-hit worker can be
// queued again with new limits and a progress note, and nothing else can.
func TestResumeOnlyLimitedOrInterrupted(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w, err := store.Create(ctx, definition("Search"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume(ctx, w.ID, 40, 300); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued worker resumed: %v", err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCallLog(ctx, w.ID, LogToolCall, "search", `{"q":"news"}`); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, w.ID, LimitReached, ToolLimit, "ran out", ""); err != nil {
		t.Fatal(err)
	}
	got, err := store.Resume(ctx, w.ID, 40, 300)
	if err != nil || got.Status != Queued || got.Definition.MaxToolCalls != 40 || got.Definition.MaxSeconds != 300 {
		t.Fatalf("resume: %#v, %v", got, err)
	}
	note, _ := store.PendingGuidance(ctx, w.ID, 10)
	if len(note) != 1 || !strings.Contains(note[0].Content, `{"q":"news"}`) {
		t.Fatalf("progress note: %#v", note)
	}
	if _, err := store.Resume(ctx, "missing", 40, 300); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing worker: %v", err)
	}
}

// TestResumeEnforcesLimitCeilings checks that Resume refuses limits above the
// ceilings Create enforces, and accepts limits exactly at them.
func TestResumeEnforcesLimitCeilings(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w, err := store.Create(ctx, definition("Search"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, w.ID, LimitReached, ToolLimit, "ran out", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume(ctx, w.ID, MaxToolCalls+1, 300); err == nil {
		t.Fatal("resume above the tool-call ceiling accepted")
	}
	if _, err := store.Resume(ctx, w.ID, 40, MaxRunSeconds+1); err == nil {
		t.Fatal("resume above the seconds ceiling accepted")
	}
	got, err := store.Resume(ctx, w.ID, MaxToolCalls, MaxRunSeconds)
	if err != nil || got.Definition.MaxToolCalls != MaxToolCalls || got.Definition.MaxSeconds != MaxRunSeconds {
		t.Fatalf("resume at the ceilings: %#v, %v", got, err)
	}
}

// TestResumeNoteIncludesLatestSummary checks that a resumed worker is given its
// own latest context summary, which covers work the recent-call lists cannot.
func TestResumeNoteIncludesLatestSummary(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w, err := store.Create(ctx, definition("Search"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE context_summaries (id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL UNIQUE, scope TEXT NOT NULL, text TEXT NOT NULL, created_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"older notes", "newest notes"} {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO context_summaries(key, scope, text, created_at) VALUES (?, ?, ?, 'x')`, fmt.Sprint(i), "worker:"+w.ID, text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, w.ID, LimitReached, ToolLimit, "ran out", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume(ctx, w.ID, 40, 300); err != nil {
		t.Fatal(err)
	}
	note, _ := store.PendingGuidance(ctx, w.ID, 10)
	if len(note) != 1 || !strings.Contains(note[0].Content, "newest notes") || strings.Contains(note[0].Content, "older notes") {
		t.Fatalf("progress note: %#v", note)
	}
}

// TestStopRequestWinsOverTerminalStates checks that a stop request committed
// while a worker ran blocks the completed and limit-reached states, survives a
// failure record, and allows the stopped state to be recorded.
func TestStopRequestWinsOverTerminalStates(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workers.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	outputs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outputs.Close() })
	worker, err := store.Create(ctx, definition("Research"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	output, err := outputs.Save(ctx, results.Input{TaskID: worker.ID, Text: "output"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RequestStop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct {
		status Status
		reason Reason
		result string
	}{
		{Completed, "", output.ID},
		{LimitReached, ToolLimit, ""},
	} {
		if err := store.Finish(ctx, worker.ID, attempt.status, attempt.reason, "summary", attempt.result); !errors.Is(err, ErrConflict) {
			t.Fatalf("finish %s ignored a pending stop: %v", attempt.status, err)
		}
	}
	pending, err := store.Get(ctx, worker.ID)
	if err != nil || pending.Status != Running || !pending.StopRequested {
		t.Fatalf("stop request did not survive the conflicts: %#v, %v", pending, err)
	}
	// A failure stays recordable while the stop is pending, and the request
	// survives it: nothing may erase the flag afterwards.
	if err := store.Finish(ctx, worker.ID, Failed, ExecutionError, "", ""); err != nil {
		t.Fatalf("failure record refused a pending stop: %v", err)
	}
	failed, err := store.Get(ctx, worker.ID)
	if err != nil || failed.Status != Failed || !failed.StopRequested {
		t.Fatalf("failure record erased the stop request: %#v, %v", failed, err)
	}
	other, err := store.Create(ctx, definition("Other"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestStop(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, other.ID, Stopped, "", "", ""); err != nil {
		t.Fatalf("stopped state refused a pending stop: %v", err)
	}
	stopped, err := store.Get(ctx, other.ID)
	if err != nil || stopped.Status != Stopped || !stopped.StopRequested {
		t.Fatalf("stopped worker: %#v, %v", stopped, err)
	}
}

// TestResumeKeepsPendingStop checks that a resume never erases a stop request:
// a worker recorded in a resumable state while a stop is pending stays put
// instead of being queued again.
func TestResumeKeepsPendingStop(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	w, err := store.Create(ctx, definition("Search"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestStop(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	// Record the limit state directly: a terminal write that landed while the
	// stop request was pending left the flag standing on a resumable worker.
	if _, err := store.db.ExecContext(ctx, `UPDATE workers SET status = ?, error = ? WHERE id = ?`,
		LimitReached, ToolLimit, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume(ctx, w.ID, 40, 300); !errors.Is(err, ErrConflict) {
		t.Fatalf("resume erased a pending stop: %v", err)
	}
	got, err := store.Get(ctx, w.ID)
	if err != nil || got.Status != LimitReached || !got.StopRequested {
		t.Fatalf("resume changed a stop-requested worker: %#v, %v", got, err)
	}
}
