// Tests for the orchestrator's internal worker and result operations.
package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// modelFunc adapts a deterministic test model to the runner.
type modelFunc func(context.Context, runner.Request) (runner.Turn, error)

// Next returns the next test model turn.
func (f modelFunc) Next(ctx context.Context, req runner.Request) (runner.Turn, error) {
	return f(ctx, req)
}

// toolFunc adapts a deterministic test tool to the runner.
type toolFunc func(context.Context, string, string, []byte) (string, error)

// Call invokes the test tool dispatcher.
func (f toolFunc) Call(ctx context.Context, workerID, name string, args []byte) (string, error) {
	return f(ctx, workerID, name, args)
}

// setup creates a gateway and runner using one temporary database.
func setup(t *testing.T, model runner.Model, tools runner.Tools, limits results.Limits) (*Gateway, *runner.Runner, *workers.Store, *results.Store) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	ws, err := workers.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	rs, err := results.Open(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rs.Close() })
	run, err := runner.New(ctx, ws, rs, model, tools, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := New(ctx, ws, rs, run, Limits{MaxToolCalls: 20, MaxSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	return gateway, run, ws, rs
}

// definition provides a worker definition inside the configured limits.
func definition() workers.Definition {
	return workers.Definition{
		Goal: "Research", Instructions: "Find evidence", Model: "test",
		Tools: []string{"search"}, MaxToolCalls: 5, MaxSeconds: 60,
	}
}

// TestWorkerFlow exercises internal operations against a test worker executor.
func TestWorkerFlow(t *testing.T) {
	ctx := context.Background()
	var modelCalls int
	model := modelFunc(func(_ context.Context, req runner.Request) (runner.Turn, error) {
		modelCalls++
		if modelCalls == 1 {
			if len(req.Messages) != 1 || req.Messages[0].Text != "Focus on evidence" {
				t.Fatalf("guidance: %#v", req.Messages)
			}
			return runner.Turn{Call: &runner.ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		}
		return runner.Turn{Complete: &runner.Completion{Output: "Answer", Summary: "Done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "Evidence found", nil
	})
	gateway, run, _, _ := setup(t, model, tools, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	tooMany := definition()
	tooMany.MaxToolCalls = 21
	if _, err := gateway.Spawn(ctx, tooMany); err == nil {
		t.Fatal("worker exceeded configured tool limit")
	}
	tooLong := definition()
	tooLong.MaxSeconds = 601
	if _, err := gateway.Spawn(ctx, tooLong); err == nil {
		t.Fatal("worker exceeded configured time limit")
	}
	worker, err := gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	queued, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || queued.Worker.Status != workers.Queued || queued.Result != nil {
		t.Fatalf("queued worker: %#v, %v", queued, err)
	}
	if queued.Stats.MaxToolCalls != worker.Definition.MaxToolCalls || queued.Stats.ToolCalls != 0 ||
		queued.Stats.MaxSeconds != worker.Definition.MaxSeconds || queued.Stats.LastToolCall != "" {
		t.Fatalf("queued stats: %#v", queued.Stats)
	}
	if _, err := gateway.Guide(ctx, worker.ID, "Focus on evidence"); err != nil {
		t.Fatal(err)
	}
	listed, err := gateway.List(ctx, 0, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != worker.ID {
		t.Fatalf("worker list: %#v, %v", listed, err)
	}
	if id, err := run.RunNext(ctx); err != nil || id != worker.ID {
		t.Fatalf("run: %s, %v", id, err)
	}
	view, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || view.Worker.Status != workers.Completed || view.Result == nil ||
		view.Result.Inline == nil || *view.Result.Inline != "Answer" {
		t.Fatalf("completed worker: %#v, %v", view, err)
	}
	info, err := gateway.ResultInfo(ctx, view.Worker.ResultID)
	if err != nil || info.TaskID != worker.ID {
		t.Fatalf("result info: %#v, %v", info, err)
	}
	events, err := gateway.Events(ctx, worker.ID, 0, 10)
	if err != nil || len(events) != 3 || events[2].Status != workers.Completed {
		t.Fatalf("worker events: %#v, %v", events, err)
	}
	found, err := gateway.SearchResults(ctx, "evidence", 0, 10)
	if err != nil || len(found.Hits) != 1 || found.Hits[0].Excerpt != "Evidence found" {
		t.Fatalf("tool result search: %#v, %v", found, err)
	}
}

// TestLargeResultPagingAndSearch keeps large content bounded and accessible.
func TestLargeResultPagingAndSearch(t *testing.T) {
	ctx := context.Background()
	model := modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
		return runner.Turn{}, errors.New("unexpected model call")
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	gateway, _, ws, rs := setup(t, model, tools, results.Limits{ChunkBytes: 65536, MaxBytes: 200000})
	worker, err := gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	text := "needle " + strings.Repeat("é", 70000)
	output, err := rs.Save(ctx, results.Input{TaskID: worker.ID, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Finish(ctx, worker.ID, workers.Completed, "", "Done", output.ID); err != nil {
		t.Fatal(err)
	}
	view, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || view.Result == nil || view.Result.Inline != nil || view.Result.RetrievalHint == "" {
		t.Fatalf("large result view: %#v, %v", view, err)
	}
	var reconstructed strings.Builder
	start := 1
	for start != 0 {
		page, err := gateway.ReadResult(ctx, output.ID, start, 16)
		if err != nil {
			t.Fatal(err)
		}
		var size int
		for _, chunk := range page.Chunks {
			size += len(chunk.Text)
			reconstructed.WriteString(chunk.Text)
		}
		if size > maxReadBytes || len(page.Chunks) == 0 {
			t.Fatalf("invalid result page: %#v", page)
		}
		start = page.NextChunk
	}
	if reconstructed.String() != text {
		t.Fatal("paging lost result content")
	}
	second, err := rs.Save(ctx, results.Input{TaskID: "other", Text: "needle other"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := gateway.SearchResults(ctx, "needle", 0, 1)
	if err != nil || len(first.Hits) != 1 || !first.More || !first.Hits[0].ExcerptTruncated ||
		len(first.Hits[0].Excerpt) > maxSnippetBytes || !utf8.ValidString(first.Hits[0].Excerpt) {
		t.Fatalf("first search page: %#v, %v", first, err)
	}
	next, err := gateway.SearchResults(ctx, "needle", first.NextOffset, 1)
	if err != nil || len(next.Hits) != 1 || next.More || next.Hits[0].ResultID != second.ID {
		t.Fatalf("second search page: %#v, %v", next, err)
	}
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `DELETE FROM content_chunks WHERE number = 1 AND item_id IN (SELECT id FROM content_items WHERE kind = 'result' AND ref = ?)`, output.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := gateway.ReadResult(ctx, output.ID, 1, 16); err == nil {
		t.Fatal("missing chunk was silently skipped")
	}
}

// TestIncompleteResultDoesNotInline prevents partial output appearing complete.
func TestIncompleteResultDoesNotInline(t *testing.T) {
	ctx := context.Background()
	model := modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
		return runner.Turn{}, errors.New("unexpected model call")
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	gateway, _, ws, rs := setup(t, model, tools, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker, err := gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	output, err := rs.Save(ctx, results.Input{TaskID: worker.ID, Text: "partial", Incomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Finish(ctx, worker.ID, workers.Failed, workers.ExecutionError, "Incomplete", output.ID); err != nil {
		t.Fatal(err)
	}
	view, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || view.Result == nil || view.Result.Inline != nil || !view.Result.Info.Incomplete || view.Result.RetrievalHint == "" {
		t.Fatalf("incomplete result: %#v, %v", view, err)
	}
}

// TestStopCancelsActiveWorker routes the request through the active runner.
func TestStopCancelsActiveWorker(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	model := modelFunc(func(ctx context.Context, _ runner.Request) (runner.Turn, error) {
		close(started)
		<-ctx.Done()
		return runner.Turn{}, ctx.Err()
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	gateway, run, _, _ := setup(t, model, tools, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	worker, err := gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := run.RunNext(ctx); done <- err }()
	<-started
	if err := gateway.Stop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, runner.ErrStopped) {
		t.Fatalf("stop: %v", err)
	}
	view, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || view.Worker.Status != workers.Stopped || view.Result == nil || !view.Result.Info.Incomplete {
		t.Fatalf("stopped worker: %#v, %v", view, err)
	}
}

// TestInvalidConfigurationAndPages rejects mismatched stores and oversized pages.
func TestInvalidConfigurationAndPages(t *testing.T) {
	ctx := context.Background()
	model := modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
		return runner.Turn{}, errors.New("unexpected model call")
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) {
		return "", errors.New("unexpected tool call")
	})
	gateway, run, ws, rs := setup(t, model, tools, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if _, err := New(ctx, ws, rs, run, Limits{MaxToolCalls: 0, MaxSeconds: 10}); err == nil {
		t.Fatal("invalid limits accepted")
	}
	if _, err := New(ctx, ws, rs, run, Limits{MaxToolCalls: workers.MaxToolCalls + 1, MaxSeconds: 10}); err == nil {
		t.Fatal("limit above the hard ceiling accepted")
	}
	other, err := results.Open(ctx, filepath.Join(t.TempDir(), "other.db"), results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := New(ctx, ws, other, run, Limits{MaxToolCalls: 20, MaxSeconds: 600}); err == nil {
		t.Fatal("mismatched stores accepted")
	}
	_, otherRunner, _, _ := setup(t, model, tools, results.Limits{ChunkBytes: 16, MaxBytes: 128})
	if _, err := New(ctx, ws, rs, otherRunner, Limits{MaxToolCalls: 20, MaxSeconds: 600}); err == nil {
		t.Fatal("runner with a different database accepted")
	}
	if _, err := gateway.ReadResult(ctx, "missing", 1, maxReadChunks+1); err == nil {
		t.Fatal("oversized read accepted")
	}
	if _, err := gateway.SearchResults(ctx, "word", 0, maxSearchHits+1); err == nil {
		t.Fatal("oversized search accepted")
	}
	if _, err := gateway.List(ctx, 0, maxWorkerList+1); err == nil {
		t.Fatal("oversized worker list accepted")
	}
	if _, err := gateway.Inspect(ctx, "missing"); !errors.Is(err, workers.ErrNotFound) {
		t.Fatalf("missing worker: %v", err)
	}
	def := definition()
	def.Goal = strings.Repeat("é", 200)
	worker, err := gateway.Spawn(ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := gateway.List(ctx, 0, 1)
	if err != nil || len(listed) != 1 || !listed[0].GoalTruncated ||
		len(listed[0].Goal) > maxGoalBytes || !utf8.ValidString(listed[0].Goal) {
		t.Fatalf("worker list excerpt: %#v, %v", listed, err)
	}
	if err := gateway.Stop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	view, err := gateway.Inspect(ctx, worker.ID)
	if err != nil || view.Worker.Status != workers.Stopped || view.Result != nil {
		t.Fatalf("queued stop: %#v, %v", view, err)
	}
}
