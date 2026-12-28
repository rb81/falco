// Tests for the user-facing Save to Library routes: an attachment's retained
// original and a generated artifact are copied into the Library, marked as
// added by the user, only when the user asks; duplicates add nothing.
package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/redact"
	"falco/internal/storage"
)

// saveTestPNG is a small valid PNG for the attachment fixture.
var saveTestPNG = func() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}()

// saveLibraryServer returns a server with the Library, the artifact and
// attachment stores and a redactor, over a fresh database.
func saveLibraryServer(t *testing.T) (*Server, *sql.DB, *library.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(db)
	s := &Server{d: Deps{
		DB: db, Library: lib, Artifacts: artifacts.NewStore(db), Attachments: attachments.NewStore(db, nil),
		Redactor: func() *redact.Redactor { return red },
	}}
	return s, db, lib
}

// postSave calls one save route and decodes the answer.
func postSave(t *testing.T, s *Server, handler http.HandlerFunc, id string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/x/"+id+"/library", nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	handler(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// checkScopedSaveDuplicate verifies that a chat save reuses a workspace-linked
// file rather than making it global.
func checkScopedSaveDuplicate(t *testing.T, s *Server, db *sql.DB, handler http.HandlerFunc, sourceID, fileID string) {
	t.Helper()
	const workspace = "save-test"
	if _, err := db.ExecContext(t.Context(), `INSERT INTO workspaces(id, name, name_key, created_at, updated_at)
		VALUES (?, 'Save test', 'save test', 'now', 'now')`, workspace); err != nil {
		t.Fatal(err)
	}
	if err := s.d.Library.SetWorkspaces(t.Context(), fileID, []string{workspace}); err != nil {
		t.Fatal(err)
	}
	code, out := postSave(t, s, handler, sourceID)
	file, ok := out["file"].(map[string]any)
	if code != http.StatusOK || out["duplicate"] != true || !ok || file["id"] != fileID {
		t.Fatalf("duplicate save: %d %v", code, out)
	}
	links, err := s.d.Library.WorkspaceFiles(t.Context(), workspace)
	if err != nil || len(links) != 1 || links[0].ID != fileID || links[0].Mode != library.ContextReference {
		t.Fatalf("workspace links after duplicate save: %+v, %v", links, err)
	}
}

// TestSaveArtifactToLibrary checks a generated image is copied into the
// Library as the user's file, a second save is a duplicate, and an unknown id
// is a 404.
func TestSaveArtifactToLibrary(t *testing.T) {
	ctx := context.Background()
	s, db, _ := saveLibraryServer(t)
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	prep, err := artifacts.Prepare([]artifacts.Item{{Data: png, Alt: "a cat"}})
	if err != nil {
		t.Fatal(err)
	}
	// The artifact FKs need their worker and result rows.
	for _, q := range []string{
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES ('w1', 'g', '', 'm', '[]', 1, 1, 'completed', 'now', 'now')`,
		`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
			VALUES ('r1', 'w1', 'tool', 'now', 0, 0, 0, 0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := artifacts.Insert(ctx, tx, "w1", "r1", prep); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	id := prep[0].Meta.ID

	code, out := postSave(t, s, s.saveArtifactToLibrary, id)
	if code != http.StatusCreated {
		t.Fatalf("save artifact: %d %v", code, out)
	}
	file, ok := out["file"].(map[string]any)
	if !ok || file["format"] != "image/png" || file["author"] != "user" || file["status"] != "ready" || out["duplicate"] != false {
		t.Fatalf("saved file: %v", out)
	}
	// The name falls back to the artifact's description.
	if file["name"] != "a cat" {
		t.Fatalf("saved name: %v", file["name"])
	}
	// The bytes are the artifact's.
	fileID, _ := file["id"].(string)
	_, data, err := s.d.Library.Original(ctx, fileID)
	if err != nil || len(data) != len(png) {
		t.Fatalf("saved bytes: %d, %v", len(data), err)
	}
	checkScopedSaveDuplicate(t, s, db, s.saveArtifactToLibrary, id, fileID)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM library_files`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("library files = %d, %v", n, err)
	}
	// An unknown id is a plain 404.
	if code, _ := postSave(t, s, s.saveArtifactToLibrary, "00000000000000000000000000000000"); code != http.StatusNotFound {
		t.Fatalf("unknown artifact: %d", code)
	}
}

// TestSaveAttachmentToLibrary checks an attachment's retained original is
// copied into the Library as the user's file, and an attachment without a
// retained original cannot be saved.
func TestSaveAttachmentToLibrary(t *testing.T) {
	ctx := context.Background()
	s, db, _ := saveLibraryServer(t)
	conv, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.d.Attachments.Add(ctx, conv, "photo.png", saveTestPNG)
	if err != nil {
		t.Fatal(err)
	}
	code, out := postSave(t, s, s.saveAttachmentToLibrary, a.ID)
	if code != http.StatusCreated {
		t.Fatalf("save attachment: %d %v", code, out)
	}
	file, ok := out["file"].(map[string]any)
	if !ok || file["name"] != "photo.png" || file["author"] != "user" || file["format"] != "image/png" {
		t.Fatalf("saved file: %v", out)
	}
	// The saved bytes are the retained original.
	fileID, _ := file["id"].(string)
	_, data, err := s.d.Library.Original(ctx, fileID)
	if err != nil || len(data) != len(saveTestPNG) {
		t.Fatalf("saved bytes: %d, %v", len(data), err)
	}
	checkScopedSaveDuplicate(t, s, db, s.saveAttachmentToLibrary, a.ID, fileID)
	// An attachment whose original is not retained cannot be saved: drop the
	// original row and try again.
	if _, err := db.ExecContext(ctx, `DELETE FROM attachment_originals WHERE attachment_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	code, _ = postSave(t, s, s.saveAttachmentToLibrary, a.ID)
	if code != http.StatusConflict {
		t.Fatalf("unretained original: %d", code)
	}
	// An unknown id is a plain 404.
	if code, _ := postSave(t, s, s.saveAttachmentToLibrary, "00000000000000000000000000000000"); code != http.StatusNotFound {
		t.Fatalf("unknown attachment: %d", code)
	}
}
