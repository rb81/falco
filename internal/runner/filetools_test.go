// Tests for the workers' core file tools: they are offered to workers with
// tools when the application supplies the backing, dispatched to it, refused
// when the scope lists them (spoofing) and absent without a backing.
package runner

import (
	"context"
	"strings"
	"testing"

	"falco/internal/results"
	"falco/internal/workers"
)

// fileToolsFunc adapts a function to FileTools for tests.
type fileToolsFunc func(ctx context.Context, workerID, name string, args []byte) (string, error)

func (f fileToolsFunc) Call(ctx context.Context, workerID, name string, args []byte) (string, error) {
	return f(ctx, workerID, name, args)
}

// TestWorkerFileTools runs a worker that calls document_create and checks the
// tool was offered, dispatched to the backing and answered.
func TestWorkerFileTools(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 6, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	var offered []string
	var gotName string
	var gotWorker string
	step := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		step++
		if step == 1 {
			offered = append([]string(nil), req.Definition.Tools...)
			return Turn{Call: &ToolCall{Name: DocumentCreateTool, Arguments: []byte(`{"kind":"narrative","narrative":{"format":"text","content":"hi"},"output":"csv"}`)}}, nil
		}
		if n := len(req.Messages); n > 0 {
			if !strings.Contains(req.Messages[n-1].Text, "saved reply") {
				t.Errorf("tool reply not stored: %q", req.Messages[n-1].Text)
			}
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "mcp", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	r.SetFileTools(fileToolsFunc(func(_ context.Context, workerID, name string, args []byte) (string, error) {
		gotName, gotWorker = name, workerID
		if !strings.Contains(string(args), `"kind":"narrative"`) {
			t.Errorf("args not passed through: %s", args)
		}
		return "saved reply", nil
	}))
	if _, runErr := r.RunNext(ctx); runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Completed {
		t.Fatalf("status %s (%s)", got.Status, got.Reason)
	}
	for _, name := range []string{DocumentCreateTool, EditFileLinesTool, ReadFileLinesTool, SearchHelpTool, ReadHelpTool, ReadResultTool} {
		found := false
		for _, offeredName := range offered {
			found = found || offeredName == name
		}
		if !found {
			t.Errorf("tool %s not offered; offered: %v", name, offered)
		}
	}
	if gotName != DocumentCreateTool || gotWorker != w.ID {
		t.Fatalf("dispatched %q for worker %q", gotName, gotWorker)
	}
}

// TestWorkerFileToolsGating checks the tools stay away from workers without
// tools, refuse a scope that lists them, and stay absent without a backing.
func TestWorkerFileToolsGating(t *testing.T) {
	ctx := context.Background()

	// A worker with no tools is not offered the file tools and cannot call them.
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		step++
		if step == 1 {
			for _, name := range req.Definition.Tools {
				if isFileTool(name) {
					t.Errorf("file tool %s offered to a tool-less worker", name)
				}
				if isHelpTool(name) {
					t.Errorf("help tool %s offered to a tool-less worker", name)
				}
			}
			return Turn{Call: &ToolCall{Name: DocumentCreateTool, Arguments: []byte(`{}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "mcp", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	r.SetFileTools(fileToolsFunc(func(context.Context, string, string, []byte) (string, error) {
		t.Error("backing called for a tool-less worker")
		return "", nil
	}))
	if _, runErr := r.RunNext(ctx); runErr == nil {
		t.Fatal("unauthorized call must return an error")
	}
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Failed {
		t.Fatalf("unauthorized call must fail the worker, got %s", got.Status)
	}

	// A scope that lists a core file tool is refused as spoofing.
	ws2, rs2 := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w2, err := ws2.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{DocumentCreateTool, SearchHelpTool, ReadHelpTool}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	model2 := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	r2, err := New(ctx, ws2, rs2, model2, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	r2.SetFileTools(fileToolsFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }))
	if _, runErr := r2.RunNext(ctx); runErr == nil {
		t.Fatal("spoofed scope must return an error")
	}
	got2, _ := ws2.Get(ctx, w2.ID)
	if got2.Status != workers.Failed || got2.Reason != workers.ExecutionError {
		t.Fatalf("spoofed scope must fail: %s %q", got2.Status, got2.Reason)
	}

	// Without a backing, a worker with tools is not offered the file tools.
	ws3, rs3 := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w3, err := ws3.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	model3 := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		for _, name := range req.Definition.Tools {
			if isFileTool(name) {
				t.Errorf("file tool %s offered without a backing", name)
			}
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	r3, err := New(ctx, ws3, rs3, model3, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, runErr := r3.RunNext(ctx); runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	got3, _ := ws3.Get(ctx, w3.ID)
	if got3.Status != workers.Completed {
		t.Fatalf("status %s", got3.Status)
	}
}

// TestReservedFileToolNamesWithoutBacking checks that the five core tool names
// are reserved even when no file backing is configured: a worker scope that
// lists one is refused, not silently passed through.
func TestReservedFileToolNamesWithoutBacking(t *testing.T) {
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 100, MaxBytes: 4096})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m",
		Tools: []string{"search", ReadFileLinesTool}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	tools := toolFunc(func(context.Context, string, string, []byte) (string, error) { return "mcp", nil })
	r, err := New(ctx, ws, rs, model, tools, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately no SetFileTools: the reservation must not depend on it.
	if _, runErr := r.RunNext(ctx); runErr == nil {
		t.Fatal("a scope listing a reserved core tool must be refused without a backing")
	}
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Failed || got.Reason != workers.ExecutionError {
		t.Fatalf("reserved-name scope must fail the worker, got %s %q", got.Status, got.Reason)
	}
}
