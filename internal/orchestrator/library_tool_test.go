// Tests for the agent's Library write tools: gating, authorship rules and the
// approval wait on deleting a file the agent did not add.
package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/library"
)

// TestLibraryWriteTools checks the agent can add, edit and delete its own file,
// is refused edits to the owner's, and only files a request to delete them.
func TestLibraryWriteTools(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	call := func(name, args string) (string, bool, error) {
		return f.loop.dispatchForConversation(ctx, f.conv, name, []byte(args))
	}
	out, mutating, err := call("write_library", `{"name":"plan","content":"alpha plan"}`)
	if err != nil || !mutating || !strings.Contains(out, "plan.md") {
		t.Fatalf("write: %s %v %v", out, mutating, err)
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	id := ""
	for _, file := range files {
		if file.Author == library.AuthorAgent {
			id = file.ID
		}
	}
	if id == "" {
		t.Fatalf("no agent file: %+v", files)
	}
	if _, _, err := call("edit_library", `{"file_id":"`+id+`","content":"beta plan"}`); err != nil {
		t.Fatalf("edit own: %v", err)
	}
	user, _, err := lib.Add(ctx, "theirs.txt", []byte("their words"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, mutating, err = call("edit_library", `{"file_id":"`+user.ID+`","content":"x"}`)
	if !errors.Is(err, library.ErrNotAgentFile) || mutating {
		t.Fatalf("edit user file must be recoverable feedback: %v %v", err, mutating)
	}
	if _, ok := recoverableOperationError(err); !ok {
		t.Fatal("refusal is not reported back to the model")
	}
	out, _, err = call("delete_library", `{"file_id":"`+user.ID+`"}`)
	if err != nil || !strings.Contains(out, `"waiting_for_owner":true`) {
		t.Fatalf("delete user file: %s %v", out, err)
	}
	if _, err := lib.Get(ctx, user.ID); err != nil {
		t.Fatalf("user file removed without approval: %v", err)
	}
	if out, _, err = call("delete_library", `{"file_id":"`+id+`"}`); err != nil || !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("delete own: %s %v", out, err)
	}
}

// TestLibraryWriteToolsHiddenWithoutLibrary checks a loop with no Library
// never offers the write tools or runs them.
func TestLibraryWriteToolsHiddenWithoutLibrary(t *testing.T) {
	f := newRealFixture(t)
	f.loop.library = nil
	tools, err := f.loop.tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if strings.HasSuffix(tool.Name, "_library") {
			t.Fatalf("offered %s without a library", tool.Name)
		}
	}
	if _, _, err := f.loop.dispatchForConversation(context.Background(), f.conv, "write_library", []byte(`{"name":"a","content":"b"}`)); err == nil {
		t.Fatal("write ran without a library")
	}
}
