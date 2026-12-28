// Tests workspace storage: validation, name uniqueness, moving conversations
// and the rule that deleting a workspace keeps its conversations.
package workspaces

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/storage"
)

// open returns a store over a fresh database and a helper that creates a conversation.
func open(t *testing.T) (*Store, context.Context, func() string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/w.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db), ctx, func() string {
		id, err := inbox.CreateConversation(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
}

// TestValidation rejects bad names and instruction text, and never truncates.
func TestValidation(t *testing.T) {
	s, ctx, _ := open(t)
	for _, name := range []string{"", "   ", "two\nlines", "tab\there", "nul\x00", "sep\u2028x", strings.Repeat("a", 81), "bad\xff"} {
		if _, err := s.Create(ctx, name, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	for _, text := range []string{"nul\x00", strings.Repeat("a", MaxInstructionsBytes+1), "bad\xff"} {
		if _, err := s.Create(ctx, "ok", text); !errors.Is(err, ErrInvalid) {
			t.Errorf("instructions %.10q: %v", text, err)
		}
	}
	full := strings.Repeat("é", MaxInstructionsBytes/2)
	w, err := s.Create(ctx, "  "+strings.Repeat("a", 80)+"  ", full)
	if err != nil || w.Instructions != full || len(w.Name) != 80 {
		t.Fatalf("limits are allowed: %v %d", err, len(w.Name))
	}
	if e, err := s.Update(ctx, w.ID, "x", ""); err != nil || e.Instructions != "" {
		t.Fatalf("empty instructions are allowed: %+v %v", e, err)
	}
}

// TestUniqueNames compares names ignoring case, including non-ASCII letters.
func TestUniqueNames(t *testing.T) {
	s, ctx, _ := open(t)
	a, err := s.Create(ctx, "Étude", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "éTUDE", ""); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	b, _ := s.Create(ctx, "Other", "")
	if _, err := s.Update(ctx, b.ID, "ÉTUDE", ""); !errors.Is(err, ErrExists) {
		t.Fatalf("rename onto another: %v", err)
	}
	if _, err := s.Update(ctx, a.ID, "ÉTUDE", "kept"); err != nil {
		t.Fatalf("recasing own name: %v", err)
	}
	if _, err := s.Update(ctx, "nope", "Z", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	list, _ := s.List(ctx)
	// The seeded Back Office workspace sorts first by name.
	if len(list) != 3 || list[0].Name != "Back Office" || !list[0].System || list[1].Name != "Other" || list[2].Name != "ÉTUDE" {
		t.Fatalf("list: %+v", list)
	}
}

// TestMoveAndDelete checks moving, unknown ids and that delete keeps chats.
func TestMoveAndDelete(t *testing.T) {
	s, ctx, newChat := open(t)
	w, _ := s.Create(ctx, "Work", "Use British spelling.")
	in, out := newChat(), newChat()
	if err := s.SetConversation(ctx, in, w.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.InstructionsFor(ctx, in); got != "Use British spelling." {
		t.Fatalf("instructions for member: %q", got)
	}
	if got, _ := s.InstructionsFor(ctx, out); got != "" {
		t.Fatalf("instructions for non-member: %q", got)
	}
	if err := s.SetConversation(ctx, in, "unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown workspace: %v", err)
	}
	if err := s.SetConversation(ctx, "unknown", w.ID); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("unknown conversation: %v", err)
	}
	if err := s.Delete(ctx, w.ID, LibraryUnset); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, w.ID, LibraryUnset); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if got, err := s.InstructionsFor(ctx, in); err != nil || got != "" {
		t.Fatalf("after delete: %q %v", got, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM conversations WHERE id = ? AND workspace_id IS NULL`, in).Scan(&n); err != nil || n != 1 {
		t.Fatalf("conversation must be kept with no workspace: %d %v", n, err)
	}
	w2, _ := s.Create(ctx, "Again", "")
	_ = s.SetConversation(ctx, in, w2.ID)
	if err := s.SetConversation(ctx, in, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.InstructionsFor(ctx, in); got != "" {
		t.Fatalf("moved to none: %q", got)
	}
}

// TestLimit stops at the maximum number of workspaces. The seeded Back Office
// workspace counts towards the limit, so the user can create one fewer.
func TestLimit(t *testing.T) {
	s, ctx, _ := open(t)
	for i := 0; i < MaxWorkspaces-1; i++ {
		if _, err := s.Create(ctx, fmt.Sprintf("w%d", i), ""); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if _, err := s.Create(ctx, "one more", ""); !errors.Is(err, ErrLimit) {
		t.Fatalf("limit: %v", err)
	}
}

// TestDeleteKeepsWorkspaceRecords checks that deleting a workspace preserves
// plugin records and their search copy, including colliding record IDs.
func TestDeleteKeepsWorkspaceRecords(t *testing.T) {
	s, ctx, newConv := open(t)
	digest := strings.Repeat("d", 32)
	for _, q := range []string{
		`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at) VALUES ('p', '1', 'channel', CAST('` + digest + `' AS BLOB), 's', '{}', 0, 'now')`,
		`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at) VALUES ('i', 'p', '1', 'i', 1, 1, '{}', CAST('` + digest + `' AS BLOB), 'now', 'now')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w, _ := s.Create(ctx, "Work", "")
	other, _ := s.Create(ctx, "Other", "")
	for _, ws := range []any{w.ID, other.ID, nil} {
		if _, err := s.db.Exec(`INSERT INTO plugin_records(instance_id, collection, id, workspace_id, data, bytes, updated_at) VALUES ('i', 'c', 'r', ?, '{}', 2, 'now')`, ws); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO content_items(kind, ref, workspace, thread, title, bytes, chunk_count, truncated, created_at) VALUES ('record', 'i/c/x/r/f', ?, '', 't', 1, 0, 0, 'now')`, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, w.ID, LibraryUnset); err != nil {
		t.Fatal(err)
	}
	var rows, items int
	s.db.QueryRow(`SELECT count(*) FROM plugin_records`).Scan(&rows)
	s.db.QueryRow(`SELECT count(*) FROM content_items`).Scan(&items)
	if rows != 3 || items != 1 {
		t.Fatalf("records %d (want 3), items %d (want 1)", rows, items)
	}
	conv := newConv()
	if err := s.SetConversation(ctx, conv, other.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.WorkspaceOf(ctx, conv); err != nil || got != other.ID {
		t.Fatalf("WorkspaceOf: %q %v", got, err)
	}
	if got, _ := s.WorkspaceOf(ctx, "missing"); got != "" {
		t.Fatalf("missing conversation: %q", got)
	}
}

// TestDeleteKeepsLibraryFiles checks workspace deletion never deletes files.
func TestDeleteKeepsLibraryFiles(t *testing.T) {
	s, ctx, _ := open(t)
	lib := library.New(s.db)
	setup := func(name string) (string, string) {
		w, err := s.Create(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		f, _, err := lib.Add(ctx, name+".txt", []byte("notes for "+name), w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib.Step(ctx); err != nil {
			t.Fatal(err)
		}
		return w.ID, f.ID
	}

	w, f := setup("keepers")
	if n, err := s.LibraryFiles(ctx, w); err != nil || n != 1 {
		t.Fatalf("count %d %v", n, err)
	}
	if err := s.Delete(ctx, w, LibraryChoice("maybe")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad choice: %v", err)
	}
	if err := s.Delete(ctx, w, LibraryDelete); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delete files option: %v", err)
	}
	if _, err := s.Get(ctx, w); err != nil {
		t.Fatalf("workspace must survive a refused delete: %v", err)
	}
	if err := s.Delete(ctx, w, LibraryUnset); err != nil {
		t.Fatal(err)
	}
	got, err := lib.Get(ctx, f)
	if err != nil || len(got.Workspaces) != 0 || got.Status != library.StatusReady {
		t.Fatalf("promoted: %+v %v", got, err)
	}
	if p, _ := lib.Search(ctx, library.Visible{}, "keepers", 0, 5, "keyword"); len(p.Hits) != 1 {
		t.Fatalf("promoted file must be global: %+v", p)
	}

	// A workspace without files can also be deleted.
	empty, _ := s.Create(ctx, "empty", "")
	if err := s.Delete(ctx, empty.ID, LibraryUnset); err != nil {
		t.Fatal(err)
	}
}

// TestDeleteSharedLibraryFile checks a file tagged with another workspace too
// keeps living and retains its other workspace link.
func TestDeleteSharedLibraryFile(t *testing.T) {
	s, ctx, _ := open(t)
	lib := library.New(s.db)
	a, _ := s.Create(ctx, "a", "")
	b, _ := s.Create(ctx, "b", "")
	shared, _, err := lib.Add(ctx, "shared.txt", []byte("shared notes"), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lib.SetWorkspaces(ctx, shared.ID, []string{a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.LibraryFiles(ctx, a.ID); err != nil || n != 0 {
		t.Fatalf("shared files are not counted: %d %v", n, err)
	}
	if err := s.Delete(ctx, a.ID, LibraryUnset); err != nil {
		t.Fatalf("no choice needed: %v", err)
	}
	got, err := lib.Get(ctx, shared.ID)
	if err != nil || len(got.Workspaces) != 1 || got.Workspaces[0] != b.ID {
		t.Fatalf("shared file: %+v %v", got, err)
	}
	if n, _ := s.LibraryFiles(ctx, b.ID); n != 1 {
		t.Fatalf("now b alone holds it: %d", n)
	}
	if err := s.Delete(ctx, b.ID, LibraryUnset); err != nil {
		t.Fatalf("delete last workspace: %v", err)
	}
	if got, err := lib.Get(ctx, shared.ID); err != nil || len(got.Workspaces) != 0 {
		t.Fatalf("file remains unlinked: %+v %v", got, err)
	}
}

// TestSystemWorkspace checks the seeded Back Office workspace: it is found
// through System, refuses rename, edit and delete, and refuses chats moved
// into it by hand, while chats move out of it freely.
func TestSystemWorkspace(t *testing.T) {
	s, ctx, newChat := open(t)
	bo, err := s.System(ctx)
	if err != nil {
		t.Fatalf("system workspace: %v", err)
	}
	if !bo.System || bo.Name == "" || bo.Instructions == "" {
		t.Fatalf("system workspace: %+v", bo)
	}
	if _, err := s.Update(ctx, bo.ID, "Renamed", ""); !errors.Is(err, ErrSystem) {
		t.Fatalf("rename system workspace: %v", err)
	}
	if _, err := s.Update(ctx, bo.ID, bo.Name, "edited"); !errors.Is(err, ErrSystem) {
		t.Fatalf("edit system workspace: %v", err)
	}
	if err := s.Delete(ctx, bo.ID, LibraryUnset); !errors.Is(err, ErrSystem) {
		t.Fatalf("delete system workspace: %v", err)
	}
	in, out := newChat(), newChat()
	if err := s.SetConversation(ctx, in, bo.ID); !errors.Is(err, ErrSystem) {
		t.Fatalf("move into system workspace: %v", err)
	}
	if err := s.SetConversations(ctx, []string{in, out}, bo.ID); !errors.Is(err, ErrSystem) {
		t.Fatalf("bulk move into system workspace: %v", err)
	}
	// A trigger puts a chat there directly (the app writes the column). Hand
	// moves are refused in both directions: into the Back Office and out of
	// it — a user message in the chat (Promote) is the only way out.
	if _, err := s.db.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, bo.ID, in); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkspaceOf(ctx, in); got != bo.ID {
		t.Fatalf("workspace of trigger chat: %q", got)
	}
	w, _ := s.Create(ctx, "Mine", "")
	if err := s.SetConversation(ctx, in, w.ID); !errors.Is(err, ErrSystem) {
		t.Fatalf("move out of system workspace to a user workspace: %v", err)
	}
	if err := s.SetConversation(ctx, in, ""); !errors.Is(err, ErrSystem) {
		t.Fatalf("move out of system workspace to none: %v", err)
	}
	if err := s.SetConversations(ctx, []string{out, in}, ""); !errors.Is(err, ErrSystem) {
		t.Fatalf("bulk move out of system workspace: %v", err)
	}
	// The refused moves changed nothing, including the other chat in the batch.
	if got, _ := s.WorkspaceOf(ctx, in); got != bo.ID {
		t.Fatalf("refused move changed the Back Office chat: %q", got)
	}
	if got, _ := s.WorkspaceOf(ctx, out); got != "" {
		t.Fatalf("refused bulk move changed the other chat: %q", got)
	}
	// Promote is the sanctioned exit and still works.
	if moved, err := s.Promote(ctx, in); err != nil || !moved {
		t.Fatalf("promote out of system workspace: %v %v", moved, err)
	}
	if got, _ := s.WorkspaceOf(ctx, in); got != "" {
		t.Fatalf("promoted chat workspace: %q", got)
	}
}

// TestSetHidden checks the hide toggle saves and reads back, and refuses an
// unknown workspace.
func TestSetHidden(t *testing.T) {
	s, ctx, _ := open(t)
	bo, err := s.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bo.Hidden {
		t.Fatal("Back Office starts visible")
	}
	if err := s.SetHidden(ctx, bo.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.System(ctx); !got.Hidden {
		t.Fatal("hidden flag did not save")
	}
	if err := s.SetHidden(ctx, bo.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.System(ctx); got.Hidden {
		t.Fatal("hidden flag did not clear")
	}
	if err := s.SetHidden(ctx, "nope", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown workspace: %v", err)
	}
}

// TestPromote checks a chat in the system workspace moves to the global list,
// while chats elsewhere are left alone.
func TestPromote(t *testing.T) {
	s, ctx, newChat := open(t)
	bo, err := s.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inBO, elsewhere, loose := newChat(), newChat(), newChat()
	w, _ := s.Create(ctx, "Mine", "")
	if _, err := s.db.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, bo.ID, inBO); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConversation(ctx, elsewhere, w.ID); err != nil {
		t.Fatal(err)
	}
	moved, err := s.Promote(ctx, inBO)
	if err != nil || !moved {
		t.Fatalf("promote Back Office chat: %v %v", moved, err)
	}
	if got, _ := s.WorkspaceOf(ctx, inBO); got != "" {
		t.Fatalf("promoted chat workspace: %q", got)
	}
	for _, id := range []string{elsewhere, loose} {
		if moved, err := s.Promote(ctx, id); err != nil || moved {
			t.Fatalf("promote untouched chat %s: %v %v", id, moved, err)
		}
	}
	if got, _ := s.WorkspaceOf(ctx, elsewhere); got != w.ID {
		t.Fatalf("user workspace chat moved: %q", got)
	}
}
