// Tests the workspace delete choice for library files at the API level.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"falco/internal/library"
	"falco/internal/storage"
	"falco/internal/workspaces"
)

// TestWorkspaceDeleteLibraryChoice checks the 409 without a choice, the 400
// for a bad value, the file count on GET, and both choices.
func TestWorkspaceDeleteLibraryChoice(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ws := workspaces.New(db)
	lib := library.New(db)
	s := &Server{d: Deps{DB: db, Workspaces: ws}}
	mux := http.NewServeMux()
	s.workspaceRoutes(mux)
	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	make1 := func(name string) string {
		w, err := ws.Create(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := lib.Add(ctx, name+".txt", []byte("text "+name), w.ID); err != nil {
			t.Fatal(err)
		}
		return w.ID
	}

	id := make1("alpha")
	var got struct {
		LibraryFiles *int `json:"library_files"`
	}
	rec := do("GET", "/api/workspaces/"+id)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.LibraryFiles == nil || *got.LibraryFiles != 1 {
		t.Fatalf("count: %d %s", rec.Code, rec.Body)
	}
	if rec := do("DELETE", "/api/workspaces/"+id); rec.Code != 409 {
		t.Fatalf("no choice: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/workspaces/"+id+"?library=maybe"); rec.Code != 400 {
		t.Fatalf("bad choice: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/workspaces/"+id+"?library=promote"); rec.Code != 204 {
		t.Fatalf("promote: %d", rec.Code)
	}
	if u, _ := lib.Usage(ctx); u.Files != 1 {
		t.Fatalf("promoted file missing: %+v", u)
	}
	// A file shared with another workspace is not counted and needs no choice.
	id = make1("shared")
	other, err := ws.Create(ctx, "other", "")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := lib.List(ctx, library.Visible{Only: true, Workspace: id}, 0, 10)
	if err := lib.SetWorkspaces(ctx, files[0].ID, []string{id, other.ID}); err != nil {
		t.Fatal(err)
	}
	rec = do("GET", "/api/workspaces/"+id)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.LibraryFiles == nil || *got.LibraryFiles != 0 {
		t.Fatalf("shared count: %d %s", rec.Code, rec.Body)
	}
	if rec := do("DELETE", "/api/workspaces/"+id); rec.Code != 204 {
		t.Fatalf("shared delete: %d", rec.Code)
	}
	if got, err := lib.Get(ctx, files[0].ID); err != nil || len(got.Workspaces) != 1 || got.Workspaces[0] != other.ID {
		t.Fatalf("shared file after delete: %+v %v", got, err)
	}
	if u, _ := lib.Usage(ctx); u.Files != 2 {
		t.Fatalf("files before the delete choice: %+v", u)
	}
	id = make1("beta")
	if rec := do("DELETE", "/api/workspaces/"+id+"?library=delete"); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if u, _ := lib.Usage(ctx); u.Files != 2 {
		t.Fatalf("files after delete choice: %+v", u)
	}
}
