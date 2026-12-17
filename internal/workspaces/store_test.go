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
	if len(list) != 2 || list[0].Name != "Other" || list[1].Name != "ÉTUDE" {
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

// TestLimit stops at the maximum number of workspaces.
func TestLimit(t *testing.T) {
	s, ctx, _ := open(t)
	for i := 0; i < MaxWorkspaces; i++ {
		if _, err := s.Create(ctx, fmt.Sprintf("w%d", i), ""); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if _, err := s.Create(ctx, "one more", ""); !errors.Is(err, ErrLimit) {
		t.Fatalf("limit: %v", err)
	}
}

// TestDeleteRemovesWorkspaceRecords checks that deleting a
// workspace removes the plugin records made in it (and their search copy) and
// leaves other workspaces and global records alone.
func TestDeleteRemovesWorkspaceRecords(t *testing.T) {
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
	if rows != 2 || items != 0 {
		t.Fatalf("records %d (want 2), items %d (want 0)", rows, items)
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

// TestDeleteLibraryChoice checks that a workspace with library files is only
// deleted after an explicit choice, and that each choice does what it says.
func TestDeleteLibraryChoice(t *testing.T) {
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
	if err := s.Delete(ctx, w, LibraryUnset); !errors.Is(err, ErrLibraryChoice) {
		t.Fatalf("no choice: %v", err)
	}
	if err := s.Delete(ctx, w, LibraryChoice("maybe")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad choice: %v", err)
	}
	if _, err := s.Get(ctx, w); err != nil {
		t.Fatalf("workspace must survive a refused delete: %v", err)
	}
	if err := s.Delete(ctx, w, LibraryPromote); err != nil {
		t.Fatal(err)
	}
	got, err := lib.Get(ctx, f)
	if err != nil || len(got.Workspaces) != 0 || got.Status != library.StatusReady {
		t.Fatalf("promoted: %+v %v", got, err)
	}
	if p, _ := lib.Search(ctx, library.Visible{}, "keepers", 0, 5, "keyword"); len(p.Hits) != 1 {
		t.Fatalf("promoted file must be global: %+v", p)
	}

	w, f = setup("goners")
	if err := s.Delete(ctx, w, LibraryDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.Get(ctx, f); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("deleted file remains: %v", err)
	}
	var items int
	s.db.QueryRow(`SELECT count(*) FROM content_items WHERE kind = 'library' AND workspace = ?`, w).Scan(&items)
	if items != 0 {
		t.Fatalf("%d items remain", items)
	}

	// A workspace without files needs no choice.
	empty, _ := s.Create(ctx, "empty", "")
	if err := s.Delete(ctx, empty.ID, LibraryUnset); err != nil {
		t.Fatal(err)
	}
}

// TestDeleteSharedLibraryFile checks a file tagged with another workspace too
// needs no choice and keeps living, while the deleted workspace's own files
// still do.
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
	if err := s.Delete(ctx, b.ID, LibraryUnset); !errors.Is(err, ErrLibraryChoice) {
		t.Fatalf("last owner needs a choice: %v", err)
	}
}
