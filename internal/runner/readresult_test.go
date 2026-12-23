// This file tests the worker's reserved read_result tool.
package runner

import (
	"context"
	"strings"
	"testing"

	"falco/internal/results"
	"falco/internal/workers"
)

// TestWorkerReadsItsOwnResult runs a worker that stores a long tool result,
// reads part of it back, and is refused another task's result and bad input.
func TestWorkerReadsItsOwnResult(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	foreign, err := rs.Save(ctx, results.Input{TaskID: "another-task", Tool: "search", Text: "private to the other task"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 6, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("alpha ", 20) + strings.Repeat("bravo ", 20) + strings.Repeat("charlie ", 20)
	var offered bool
	var replies []string
	step := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		step++
		for _, name := range req.Definition.Tools {
			offered = offered || name == ReadResultTool
		}
		if n := len(req.Messages); n > 0 && step > 2 {
			replies = append(replies, req.Messages[n-1].Text)
		}
		switch step {
		case 1:
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		case 2:
			id := req.Messages[0].ResultID
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"` + id + `","start":2,"count":2}`)}}, nil
		case 3:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"` + foreign.ID + `"}`)}}, nil
		case 4:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"x","count":99}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return long, nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := r.RunNext(ctx)
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Completed || !offered {
		t.Fatalf("status %s (%s, %v), tool offered: %v", got.Status, got.Reason, runErr, offered)
	}
	if !strings.Contains(replies[0], "Parts 2 to 3 of") || !strings.Contains(replies[0], "start 4") || strings.Contains(replies[0], "charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie charlie") {
		t.Fatalf("page text: %q", replies[0])
	}
	for _, text := range replies[1:] {
		if strings.Contains(text, "private to the other task") {
			t.Fatalf("a worker read another task's result: %q", text)
		}
	}
	if !strings.Contains(replies[1], "not available") || !strings.Contains(replies[2], "count between") {
		t.Fatalf("errors: %q", replies[1:])
	}
}

// TestReadResultNotForToollessWorker checks that a worker without tools gets no
// read_result tool and cannot call it.
func TestReadResultNotForToollessWorker(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", MaxToolCalls: 2, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		if len(req.Definition.Tools) != 0 {
			t.Errorf("tools offered to a tool-less worker: %v", req.Definition.Tools)
		}
		return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"x"}`)}}, nil
	})
	r, err := New(ctx, ws, rs, model, toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }), 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.RunNext(ctx)
	if got, _ := ws.Get(ctx, w.ID); got.Status != workers.Failed {
		t.Fatalf("an unauthorized read_result call must fail the worker, got %s", got.Status)
	}
}

// TestWorkerReadsHandedFile checks a tool-less worker given a file can read
// that file's stored text, and cannot read the text of a file it was not given.
func TestWorkerReadsHandedFile(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	mine, _ := rs.Save(ctx, results.Input{TaskID: "upload:att1", Tool: "pdf_text", Text: "the contract text"})
	other, _ := rs.Save(ctx, results.Input{TaskID: "upload:att2", Tool: "pdf_text", Text: "someone else's file"})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", MaxToolCalls: 4, MaxSeconds: 30, Attachments: []string{"att1"}})
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	step := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		step++
		if step > 1 {
			replies = append(replies, req.Messages[len(req.Messages)-1].Text)
		}
		switch step {
		case 1:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"` + mine.ID + `"}`)}}, nil
		case 2:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"` + other.ID + `"}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := r.RunNext(ctx)
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Completed {
		t.Fatalf("status %s (%v)", got.Status, runErr)
	}
	if !strings.Contains(replies[0], "the contract text") || !strings.Contains(replies[1], "not available") {
		t.Fatalf("replies: %q", replies)
	}
}

// TestWorkerReadsHandedLibraryFile checks a worker can read a Library file
// given to it by reference, and no other Library file.
func TestWorkerReadsHandedLibraryFile(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", MaxToolCalls: 4, MaxSeconds: 30, Attachments: []string{LibraryRefPrefix + "file1"}})
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	step := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		step++
		if step > 1 {
			replies = append(replies, req.Messages[len(req.Messages)-1].Text)
		}
		switch step {
		case 1:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"library:file1"}`)}}, nil
		case 2:
			return Turn{Call: &ToolCall{Name: ReadResultTool, Arguments: []byte(`{"result_id":"library:file2"}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	r.SetLibrary(func(_ context.Context, id string, start, count int) (LibraryPage, error) {
		return LibraryPage{Name: id, Chunks: []string{"the library text"}, First: start, Total: 1}, nil
	})
	_, runErr := r.RunNext(ctx)
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Completed {
		t.Fatalf("status %s (%v)", got.Status, runErr)
	}
	if !strings.Contains(replies[0], "the library text") || !strings.Contains(replies[1], "not available") {
		t.Fatalf("replies: %q", replies)
	}
}

// TestReadResultEmptyPageIsAnError checks that a result whose metadata and
// stored chunks disagree (a store inconsistency) fails the read with an error
// instead of panicking the runner on an empty page.
func TestReadResultEmptyPageIsAnError(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 2, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := rs.Save(ctx, results.Input{TaskID: w.ID, Tool: "search", Text: "chunk one"})
	if err != nil {
		t.Fatal(err)
	}
	// Break the store on purpose: keep the result row but remove its chunks.
	db := runnerDatabase(t, ws)
	if _, err := db.ExecContext(ctx, `DELETE FROM content_chunks`); err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, ws, rs, modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	}), toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }), 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.readResult(ctx, w.ID, []byte(`{"result_id":"`+saved.ID+`"}`)); err == nil {
		t.Fatal("an empty chunk page must be an error, not a panic")
	}
}
