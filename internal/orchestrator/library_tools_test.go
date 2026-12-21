// Tests the Library tools: only the chat agent has them, files are visible
// across workspaces, and results are marked as untrusted data.
package orchestrator

import (
	"context"
	"strings"
	"testing"

	"falco/internal/library"
	"falco/internal/workspaces"
)

// TestLibraryTools checks offering, argument checks, scope and untrusted marks.
func TestLibraryTools(t *testing.T) {
	ctx := context.Background()
	loop, db, conv := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	names := func() string {
		tools, _ := loop.tools(ctx)
		var out []string
		for _, tool := range tools {
			// The write tools have their own test; this one covers the read tools.
			if strings.HasSuffix(tool.Name, "_library") && !strings.HasPrefix(tool.Name, "write_") && !strings.HasPrefix(tool.Name, "edit_") && !strings.HasPrefix(tool.Name, "delete_") {
				out = append(out, tool.Name)
			}
		}
		return strings.Join(out, ",")
	}
	if names() != "" || loop.toolAllowed("read_library") {
		t.Fatal("tools offered without a library")
	}
	lib := library.New(db)
	loop.library = lib
	if names() != "" {
		t.Fatal("tools offered with an empty library")
	}

	ws := workspaces.New(db)
	w, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, text, workspace string) string {
		f, _, err := lib.Add(ctx, name, []byte(text), workspace)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib.Step(ctx); err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	global := add("global.txt", "harbour tide table", "")
	inWork := add("work.txt", "harbour work plan", w.ID)
	if got := names(); got != "read_library,list_library" {
		t.Fatalf("tools: %q", got)
	}

	// A chat outside a workspace sees and reads files from every workspace.
	out, mutating, err := loop.dispatchForConversation(ctx, conv, "search", []byte(`{"query":"harbour","areas":["library"],"mode":"keyword","limit":10}`))
	if err != nil || mutating || !strings.Contains(out, `"untrusted":true`) || !strings.Contains(out, "global.txt") || !strings.Contains(out, "work.txt") {
		t.Fatalf("no workspace: %q %v", out, err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conv, "read_library", []byte(`{"file_id":"`+inWork+`","start":1,"count":1}`)); err != nil {
		t.Fatalf("read a workspace file from a chat outside the workspace: %v", err)
	}

	// A chat in the workspace sees both.
	if err := ws.SetConversation(ctx, conv, w.ID); err != nil {
		t.Fatal(err)
	}
	out, _, err = loop.dispatchForConversation(ctx, conv, "search", []byte(`{"query":"harbour","areas":["library"],"mode":"keyword","limit":10}`))
	if err != nil || !strings.Contains(out, "global.txt") || !strings.Contains(out, "work.txt") {
		t.Fatalf("workspace: %q %v", out, err)
	}
	out, _, err = loop.dispatchForConversation(ctx, conv, "read_library", []byte(`{"file_id":"`+inWork+`","start":1,"count":1}`))
	if err != nil || !strings.Contains(out, "harbour work plan") || !strings.Contains(out, `"untrusted":true`) {
		t.Fatalf("read: %q %v", out, err)
	}
	out, _, err = loop.dispatchForConversation(ctx, conv, "list_library", []byte(`{"limit":10}`))
	if err != nil || !strings.Contains(out, global) || !strings.Contains(out, `"untrusted":true`) {
		t.Fatalf("list: %q %v", out, err)
	}

	for name, bad := range map[string]string{
		"read_library": `{"file_id":"x","start":0,"count":1}`,
		"list_library": `{"limit":51}`,
	} {
		if _, _, err := loop.dispatchForConversation(ctx, conv, name, []byte(bad)); err == nil {
			t.Errorf("%s accepted %s", name, bad)
		}
	}
	if _, _, err := loop.dispatchForConversation(ctx, conv, "search", []byte(`{"query":"x","limit":1,"workspace":"other"}`)); err == nil {
		t.Error("a workspace argument was accepted")
	}
}
