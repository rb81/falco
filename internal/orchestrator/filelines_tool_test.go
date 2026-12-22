// Tests for the agent's line tools: read_file_lines returns numbered lines of
// a text file, edit_file_lines applies targeted changes with the ownership
// flow, and both stay hidden without a Library.
package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/library"
)

// TestReadFileLinesTool checks ranged line reads through the dispatch path.
func TestReadFileLinesTool(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	call := func(name, args string) (string, bool, error) {
		return f.loop.dispatchForConversation(ctx, f.conv, name, []byte(args))
	}
	if _, _, err := call("write_library", `{"name":"lines","content":"a\nb\nc"}`); err != nil {
		t.Fatal(err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	var id string
	for _, file := range files {
		if file.Name == "lines.md" {
			id = file.ID
		}
	}
	if id == "" {
		t.Fatal("no lines.md")
	}

	// A range returns numbered lines and the total.
	out, _, err := call("read_file_lines", `{"file_id":"`+id+`","start":2,"count":1}`)
	if err != nil || !strings.Contains(out, `"Number":2`) || !strings.Contains(out, `"Text":"b"`) || !strings.Contains(out, `"Total":3`) {
		t.Fatalf("range read: %s %v", out, err)
	}
	// Defaults read from line 1.
	out, _, err = call("read_file_lines", `{"file_id":"`+id+`"}`)
	if err != nil || !strings.Contains(out, `"Number":1`) || !strings.Contains(out, `"Text":"c"`) {
		t.Fatalf("default read: %s %v", out, err)
	}
	// A start beyond the file is refused.
	if _, _, err := call("read_file_lines", `{"file_id":"`+id+`","start":99}`); err == nil {
		t.Fatal("start beyond the file accepted")
	}
	// A PDF has no lines.
	pdfOut, _, err := call("document_create", `{"kind":"narrative","narrative":{"format":"text","content":"body"},"output":"pdf","title":"doc"}`)
	if err != nil {
		t.Fatal(err)
	}
	var pdfID string
	files, _ = lib.List(ctx, library.Visible{All: true}, 0, 20)
	for _, file := range files {
		if file.Name == "doc.pdf" {
			pdfID = file.ID
		}
	}
	if pdfID == "" {
		t.Fatalf("no doc.pdf in %s", pdfOut)
	}
	if _, _, err := call("read_file_lines", `{"file_id":"`+pdfID+`"}`); err == nil {
		t.Fatal("line read of a PDF accepted")
	}
}

// TestEditFileLinesTool checks targeted edits with the ownership flow.
func TestEditFileLinesTool(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	call := func(name, args string) (string, bool, error) {
		return f.loop.dispatchForConversation(ctx, f.conv, name, []byte(args))
	}
	if _, _, err := call("write_library", `{"name":"notes","content":"a\nb\nc"}`); err != nil {
		t.Fatal(err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	var id string
	for _, file := range files {
		if file.Name == "notes.md" {
			id = file.ID
		}
	}

	// A file the agent added changes at once.
	out, mutating, err := call("edit_file_lines", `{"file_id":"`+id+`","edits":[{"line":2,"text":"B"},{"delete_from":3,"delete_to":3}]}`)
	if err != nil || !mutating || !strings.Contains(out, `"file_id"`) {
		t.Fatalf("edit own: %s %v %v", out, mutating, err)
	}
	_, data, err := lib.Original(ctx, id)
	if err != nil || string(data) != "a\nB" {
		t.Fatalf("original after edit: %q %v", data, err)
	}

	// A file the owner added waits for approval and stays unchanged.
	user, _, err := lib.Add(ctx, "theirs.txt", []byte("x\ny"), "")
	if err != nil {
		t.Fatal(err)
	}
	out, _, err = call("edit_file_lines", `{"file_id":"`+user.ID+`","edits":[{"line":2,"text":"Y"}]}`)
	if err != nil || !strings.Contains(out, `"waiting_for_owner":true`) {
		t.Fatalf("edit user file: %s %v", out, err)
	}
	_, data, _ = lib.Original(ctx, user.ID)
	if string(data) != "x\ny" {
		t.Fatalf("user file changed without approval: %q", data)
	}

	// Invalid edits come back as feedback and change nothing.
	_, mutating, err = call("edit_file_lines", `{"file_id":"`+id+`","edits":[{"line":99,"text":"x"}]}`)
	var fb libraryFeedback
	if !errors.As(err, &fb) || mutating {
		t.Fatalf("invalid edit: err=%v mutating=%v, want feedback", err, mutating)
	}
	_, data, _ = lib.Original(ctx, id)
	if string(data) != "a\nB" {
		t.Fatalf("file changed by a refused edit: %q", data)
	}
}

// TestLineToolsHiddenWithoutLibrary checks both tools stay hidden and refuse
// to run when the loop has no Library.
func TestLineToolsHiddenWithoutLibrary(t *testing.T) {
	f := newRealFixture(t)
	f.loop.library = nil
	tools, err := f.loop.tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "read_file_lines" || tool.Name == "edit_file_lines" {
			t.Fatalf("offered %s without a library", tool.Name)
		}
	}
	for _, name := range []string{"read_file_lines", "edit_file_lines"} {
		args := `{"file_id":"x"}`
		if name == "edit_file_lines" {
			args = `{"file_id":"x","edits":[{"line":1,"text":"y"}]}`
		}
		if _, _, err := f.loop.dispatchForConversation(context.Background(), f.conv, name, []byte(args)); err == nil {
			t.Fatalf("%s ran without a library", name)
		}
	}
}
