// These tests cover workspace-specific Library context modes and exact text.
package library

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"falco/internal/storage"
)

// migrateLibraryContext applies the version 48 migration for a Library test database.
func migrateLibraryContext(t *testing.T, s *Store) {
	t.Helper()
	var has int
	if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM pragma_table_info('library_file_workspaces')
		WHERE name = 'context_mode'`).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has == 0 {
		if _, err := s.db.ExecContext(t.Context(), `ALTER TABLE library_file_workspaces
			ADD COLUMN context_mode TEXT NOT NULL DEFAULT 'reference'
			CHECK(context_mode IN ('reference', 'full_text'))`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestWorkspaceContextModesAreIndependent checks defaults, mode changes and
// exact full text when one file is linked to two workspaces.
func TestWorkspaceContextModesAreIndependent(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	migrateLibraryContext(t, s)
	text := "Exact source text.\nKeep spacing and punctuation!"
	file := addReady(t, s, "notes.txt", text, "w1")
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}

	for _, workspace := range []string{"w1", "w2"} {
		files, err := s.WorkspaceFiles(ctx, workspace)
		if err != nil || len(files) != 1 || files[0].Mode != ContextReference {
			t.Fatalf("default mode for %s: %+v %v", workspace, files, err)
		}
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	full, err := s.WorkspaceContext(ctx, "w1")
	if err != nil || len(full) != 1 || full[0].Text != text || full[0].Mode != ContextFullText {
		t.Fatalf("full text for w1: %+v %v", full, err)
	}
	reference, err := s.WorkspaceContext(ctx, "w2")
	if err != nil || len(reference) != 1 || reference[0].Mode != ContextReference || reference[0].Text != "" {
		t.Fatalf("reference for w2: %+v %v", reference, err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w2", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextReference); err != nil {
		t.Fatal(err)
	}
	w1, err := s.WorkspaceContext(ctx, "w1")
	if err != nil || len(w1) != 1 || w1[0].Mode != ContextReference || w1[0].Text != "" {
		t.Fatalf("mode switch for w1: %+v %v", w1, err)
	}
	w2, err := s.WorkspaceContext(ctx, "w2")
	if err != nil || len(w2) != 1 || w2[0].Text != text || w2[0].Mode != ContextFullText {
		t.Fatalf("independent mode for w2: %+v %v", w2, err)
	}
	if _, err := s.RemoveWorkspace(ctx, file.ID, "w1", LastTagUnset); err != nil {
		t.Fatal(err)
	}
	w2, err = s.WorkspaceContext(ctx, "w2")
	if err != nil || len(w2) != 1 || w2[0].Text != text || w2[0].Mode != ContextFullText {
		t.Fatalf("removing one workspace changed another's mode: %+v %v", w2, err)
	}
}

// TestSaveFromChatPreservesWorkspaceModes checks that taking ownership does not
// clear workspace links or their settings, unlike an explicit global upload.
func TestSaveFromChatPreservesWorkspaceModes(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	text := "Exact workspace context."
	file, _, err := s.AddForAgent(ctx, "notes.txt", text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}

	got, err := s.SaveFromChat(ctx, "new-name.txt", []byte(text))
	if err != nil || !got.Duplicate || got.TagsChanged || got.File.ID != file.ID || got.File.Name != file.Name ||
		got.File.Author != AuthorUser || len(got.File.Workspaces) != 2 {
		t.Fatalf("duplicate chat save: %+v, %v", got, err)
	}
	for workspace, want := range map[string]ContextMode{"w1": ContextFullText, "w2": ContextReference} {
		files, err := s.WorkspaceFiles(ctx, workspace)
		if err != nil || len(files) != 1 || files[0].ID != file.ID || files[0].Mode != want {
			t.Fatalf("workspace %s: %+v, %v", workspace, files, err)
		}
	}
	got, err = s.Upload(ctx, "explicit-global.txt", []byte(text), "")
	if err != nil || !got.Duplicate || !got.TagsChanged || len(got.File.Workspaces) != 0 {
		t.Fatalf("explicit global upload: %+v, %v", got, err)
	}
}

// TestSetWorkspacesPreservesContextModes ensures replacing tags keeps every
// retained link's mode and gives only newly added links the default mode.
func TestSetWorkspacesPreservesContextModes(t *testing.T) {
	ctx := t.Context()
	s, db := open(t)
	migrateLibraryContext(t, s)
	if _, err := db.ExecContext(ctx, `INSERT INTO workspaces(id, name, name_key, created_at, updated_at)
		VALUES ('w3', 'Three', 'three', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	file := addReady(t, s, "shared.txt", "same file, independent modes", "w1")
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}

	assertModes := func(want map[string]ContextMode) {
		t.Helper()
		for workspace, mode := range want {
			files, err := s.WorkspaceFiles(ctx, workspace)
			if err != nil || len(files) != 1 || files[0].Mode != mode {
				t.Fatalf("mode for %s: %+v %v; want %q", workspace, files, err, mode)
			}
		}
	}
	// A no-op replacement, including duplicate IDs, must keep the original mode.
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w2", "w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	assertModes(map[string]ContextMode{"w1": ContextFullText, "w2": ContextReference})

	// Adding a link must not reset either surviving link; the new link defaults.
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w1", "w2", "w3"}); err != nil {
		t.Fatal(err)
	}
	assertModes(map[string]ContextMode{"w1": ContextFullText, "w2": ContextReference, "w3": ContextReference})

	// A retained full-text link stays full text when another link is removed.
	if err := s.SetWorkspaceFileMode(ctx, "w2", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaces(ctx, file.ID, []string{"w2", "w3"}); err != nil {
		t.Fatal(err)
	}
	assertModes(map[string]ContextMode{"w2": ContextFullText, "w3": ContextReference})
	if files, err := s.WorkspaceFiles(ctx, "w1"); err != nil || len(files) != 0 {
		t.Fatalf("removed link remains: %+v %v", files, err)
	}
}

// TestWorkspaceContextRejectsIncompleteText checks explicit failures for
// pending, failed, missing and truncated extraction rather than using a fallback.
func TestWorkspaceContextRejectsIncompleteText(t *testing.T) {
	ctx := t.Context()
	s, db := open(t)
	migrateLibraryContext(t, s)

	pending, _, err := s.Add(ctx, "pending.txt", []byte("pending text"), "w1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", pending.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrContextNotReady) {
		t.Fatalf("queued text error = %v", err)
	}
	if _, err := db.Exec(`UPDATE library_files SET status = ? WHERE id = ?`, StatusConverting, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrContextNotReady) {
		t.Fatalf("converting text error = %v", err)
	}
	if _, err := db.Exec(`UPDATE library_files SET status = ? WHERE id = ?`, StatusQueued, pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", pending.ID, ContextReference); err != nil {
		t.Fatal(err)
	}

	failed, _, err := s.Add(ctx, "failed.txt", []byte("  \n "), "w1")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", failed.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrContextFailed) {
		t.Fatalf("failed extraction error = %v", err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", failed.ID, ContextReference); err != nil {
		t.Fatal(err)
	}

	ready := addReady(t, s, "ready.txt", "a complete source", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", ready.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM content_items WHERE kind = ? AND ref = ?`, Kind, ready.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrContextMissing) {
		t.Fatalf("missing extracted text error = %v", err)
	}

	truncated := addReady(t, s, "truncated.txt", "original text", "w2")
	if err := s.SetWorkspaceFileMode(ctx, "w2", truncated.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE library_files SET truncated = 1 WHERE id = ?`, truncated.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w2"); !errors.Is(err, ErrContextTruncated) {
		t.Fatalf("truncated source error = %v", err)
	}
}

// TestWorkspaceContextModeSurvivesRestart ensures each link's selected mode is durable.
func TestWorkspaceContextModeSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, created_at, updated_at)
		VALUES ('w1', 'One', 'one', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	migrateLibraryContext(t, s)
	file := addReady(t, s, "restart.txt", "retained context after restart", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err := reopened.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	s = New(reopened)
	files, err := s.WorkspaceContext(ctx, "w1")
	if err != nil || len(files) != 1 || files[0].Mode != ContextFullText || files[0].Text != "retained context after restart" {
		t.Fatalf("workspace context after restart: %+v %v", files, err)
	}
}

// TestWorkspaceContextUsesReindexedText checks queued reindex errors and that
// successful reindex replaces the full-text context exactly.
func TestWorkspaceContextUsesReindexedText(t *testing.T) {
	ctx := t.Context()
	s, db := open(t)
	migrateLibraryContext(t, s)
	file := addReady(t, s, "guide.txt", "old exact content", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	replaceOriginalForTest(t, db, file.ID, "new exact content\nwith a line")
	if err := s.Reindex(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrContextNotReady) {
		t.Fatalf("reindexing error = %v", err)
	}
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	files, err := s.WorkspaceContext(ctx, "w1")
	want := "new exact content\nwith a line"
	if err != nil || len(files) != 1 || files[0].Text != want {
		t.Fatalf("reindexed full text: %+v %v", files, err)
	}
}

// TestWorkspaceContextErrorsForInvalidLinks checks link-specific validation.
func TestWorkspaceContextErrorsForInvalidLinks(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	migrateLibraryContext(t, s)
	file := addReady(t, s, "linked.txt", "text", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, "unexpected"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid mode error = %v", err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w2", file.ID, ContextFullText); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlinked file error = %v", err)
	}
	if _, err := s.WorkspaceFiles(ctx, "missing"); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("missing workspace error = %v", err)
	}
	if err := s.Delete(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
	if files, err := s.WorkspaceFiles(ctx, "w1"); err != nil || len(files) != 0 {
		t.Fatalf("deleted file remains linked: %+v %v", files, err)
	}
}

// TestWorkspaceContextHonorsCallerBudget refuses selected text before loading it all.
func TestWorkspaceContextHonorsCallerBudget(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	migrateLibraryContext(t, s)
	file := addReady(t, s, "bounded.txt", "a complete file that exceeds a small limit", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", file.ID, ContextFullText); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContextWithBudget(ctx, "w1", 8); !errors.Is(err, ErrContextBudget) {
		t.Fatalf("small budget error = %v", err)
	}
}

// TestMediaLinkIsReferenceOnly checks a media file's workspace link refuses
// the full-text mode with ErrContextMedia while reference stays allowed, and
// that a link saved as full text before the refusal (written directly here)
// still fails the runtime read with the clear no-text error as a backstop.
func TestMediaLinkIsReferenceOnly(t *testing.T) {
	ctx := t.Context()
	s, db := open(t)
	migrateLibraryContext(t, s)
	media, dup, err := s.Add(ctx, "cat.png", testPNG, "w1")
	if err != nil || dup {
		t.Fatalf("add media: dup %v err %v", dup, err)
	}
	if !IsMedia(media.Format) {
		t.Fatalf("format = %q, want a media type", media.Format)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", media.ID, ContextFullText); !errors.Is(err, ErrContextMedia) {
		t.Fatalf("media full text error = %v, want ErrContextMedia", err)
	}
	if err := s.SetWorkspaceFileMode(ctx, "w1", media.ID, ContextReference); err != nil {
		t.Fatalf("media reference: %v", err)
	}
	files, err := s.WorkspaceFiles(ctx, "w1")
	if err != nil || len(files) != 1 || files[0].Mode != ContextReference {
		t.Fatalf("media link mode: %+v %v", files, err)
	}
	// A text file next to it still accepts full text, so the refusal is
	// about media, not about the workspace or the mode value.
	text := addReady(t, s, "notes.txt", "plain text", "w1")
	if err := s.SetWorkspaceFileMode(ctx, "w1", text.ID, ContextFullText); err != nil {
		t.Fatalf("text full text: %v", err)
	}
	// Backstop: a link saved as full text before media became reference-only
	// fails the runtime read with the no-text error, not a silent substitute.
	if _, err := db.Exec(`UPDATE library_file_workspaces SET context_mode = 'full_text' WHERE workspace_id = 'w1' AND file_id = ?`, media.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkspaceContext(ctx, "w1"); !errors.Is(err, ErrNoText) {
		t.Fatalf("runtime media full text error = %v, want ErrNoText", err)
	}
}
