// Tests for the worker file-tools adapter: creation through the shared flow,
// line reads and edits gated to handed or self-created files, and the
// owner-approval flow on files the worker did not add.
package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/library"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// TestWorkerFileToolsAdapter exercises the adapter against real stores.
func TestWorkerFileToolsAdapter(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "falco.db")
	db, err := storage.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(db)
	ws, err := workers.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ft := &workerFileTools{library: lib, workers: ws, created: map[string]map[string]bool{}}

	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 8, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}

	// document_create saves through the shared flow and remembers the file.
	out, err := ft.Call(ctx, w.ID, runner.DocumentCreateTool,
		[]byte(`{"kind":"narrative","narrative":{"format":"markdown","content":"| A |\n| --- |\n| x |\n"},"output":"csv","title":"wreport"}`))
	if err != nil || !strings.Contains(out, "wreport.csv") {
		t.Fatalf("create: %q %v", out, err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	var id string
	for _, file := range files {
		if file.Name == "wreport.csv" {
			id = file.ID
			if file.Author != library.AuthorAgent {
				t.Fatalf("created file author: %s", file.Author)
			}
		}
	}
	if id == "" {
		t.Fatal("no wreport.csv in the Library")
	}

	// The worker reads back a file it created, by lines.
	out, err = ft.Call(ctx, w.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`))
	if err != nil || !strings.Contains(out, "x") || !strings.Contains(out, "Lines 1 to") {
		t.Fatalf("read own file: %q %v", out, err)
	}

	// The worker edits its own file by targeted lines.
	out, err = ft.Call(ctx, w.ID, runner.EditFileLinesTool,
		[]byte(`{"file_id":"`+id+`","edits":[{"line":2,"text":"y"}]}`))
	if err != nil || !strings.Contains(out, "Edited") {
		t.Fatalf("edit own file: %q %v", out, err)
	}
	_, data, err := lib.Original(ctx, id)
	if err != nil || string(data) != "A\ny\n" {
		t.Fatalf("original after edit: %q %v", data, err)
	}

	// Another worker cannot read or edit it.
	w2, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ft.Call(ctx, w2.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`"}`)); err == nil {
		t.Fatal("foreign worker read the file")
	}
	if _, err := ft.Call(ctx, w2.ID, runner.EditFileLinesTool, []byte(`{"file_id":"`+id+`","edits":[{"line":1,"text":"z"}]}`)); err == nil {
		t.Fatal("foreign worker edited the file")
	}

	// A file handed at spawn is readable, and editing a user-owned file files
	// an approval request while leaving it unchanged.
	user, _, err := lib.Add(ctx, "theirs.txt", []byte("p\nq"), "")
	if err != nil {
		t.Fatal(err)
	}
	w3, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", Tools: []string{"search"},
		Attachments: []string{runner.LibraryRefPrefix + user.ID}, MaxToolCalls: 4, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	out, err = ft.Call(ctx, w3.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+user.ID+`"}`))
	if err != nil || !strings.Contains(out, "q") {
		t.Fatalf("read handed file: %q %v", out, err)
	}
	out, err = ft.Call(ctx, w3.ID, runner.EditFileLinesTool,
		[]byte(`{"file_id":"`+user.ID+`","edits":[{"line":2,"text":"Q"}]}`))
	if err != nil || !strings.Contains(out, "owner must approve") {
		t.Fatalf("edit user file: %q %v", out, err)
	}
	_, data, _ = lib.Original(ctx, user.ID)
	if string(data) != "p\nq" {
		t.Fatalf("user file changed without approval: %q", data)
	}

	// Unknown fields are refused strictly.
	if _, err := ft.Call(ctx, w.ID, runner.ReadFileLinesTool, []byte(`{"file_id":"`+id+`","bogus":1}`)); err == nil {
		t.Fatal("unknown argument accepted")
	}
}
