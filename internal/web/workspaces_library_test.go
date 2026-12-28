// Tests that deleting a workspace keeps its Library files.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/library"
	"falco/internal/storage"
	"falco/internal/workspaces"
)

// TestWorkspaceDeleteKeepsLibrary checks linked files survive workspace deletion.
func TestWorkspaceDeleteKeepsLibrary(t *testing.T) {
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
	if rec := do("DELETE", "/api/workspaces/"+id+"?library=maybe"); rec.Code != 400 {
		t.Fatalf("bad choice: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/workspaces/"+id+"?library=delete"); rec.Code != 400 {
		t.Fatalf("delete files choice: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/workspaces/"+id); rec.Code != 204 {
		t.Fatalf("delete workspace: %d", rec.Code)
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
	if rec := do("DELETE", "/api/workspaces/"+id); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if u, _ := lib.Usage(ctx); u.Files != 3 {
		t.Fatalf("files after workspace delete: %+v", u)
	}
}

// TestWorkspaceLibraryContextRoutes checks saved defaults, validated updates and missing links.
func TestWorkspaceLibraryContextRoutes(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ws := workspaces.New(db)
	lib := library.New(db)
	s := &Server{d: Deps{DB: db, Workspaces: ws, Library: lib}}
	mux := http.NewServeMux()
	s.workspaceRoutes(mux)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		mux.ServeHTTP(rec, req)
		return rec
	}
	workspace, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	file, _, err := lib.Add(ctx, "notes.txt", []byte("workspace source"), workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/workspaces/" + workspace.ID + "/library-context"
	list := do("GET", base, "")
	var got struct {
		Files []library.WorkspaceFile `json:"files"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &got); err != nil || list.Code != http.StatusOK ||
		len(got.Files) != 1 || got.Files[0].ID != file.ID || got.Files[0].Mode != library.ContextReference {
		t.Fatalf("default context mode: %d %s (%v)", list.Code, list.Body, err)
	}
	update := base + "/" + file.ID
	if rec := do("PUT", update, `{"mode":"unexpected"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid mode: %d %s", rec.Code, rec.Body)
	}
	if rec := do("PUT", base+"/00000000000000000000000000000000", `{"mode":"full_text"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unlinked file: %d %s", rec.Code, rec.Body)
	}
	if rec := do("PUT", update, `{"mode":"full_text"}`); rec.Code != http.StatusOK {
		t.Fatalf("save mode: %d %s", rec.Code, rec.Body)
	}
	list = do("GET", base, "")
	if err := json.Unmarshal(list.Body.Bytes(), &got); err != nil || list.Code != http.StatusOK ||
		len(got.Files) != 1 || got.Files[0].Mode != library.ContextFullText {
		t.Fatalf("saved context mode: %d %s (%v)", list.Code, list.Body, err)
	}
	if rec := do("GET", "/api/workspaces/00000000000000000000000000000000/library-context", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown workspace: %d %s", rec.Code, rec.Body)
	}
}

// TestWorkspaceLibraryContextRefusesMediaFullText checks the API refuses the
// full-text mode for a media file's link with a clear error, while reference
// stays allowed and a text file next to it keeps both modes.
func TestWorkspaceLibraryContextRefusesMediaFullText(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ws := workspaces.New(db)
	lib := library.New(db)
	s := &Server{d: Deps{DB: db, Workspaces: ws, Library: lib}}
	mux := http.NewServeMux()
	s.workspaceRoutes(mux)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		mux.ServeHTTP(rec, req)
		return rec
	}
	workspace, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	media, _, err := lib.Add(ctx, "cat.png", png, workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := lib.Add(ctx, "notes.txt", []byte("workspace source"), workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/workspaces/" + workspace.ID + "/library-context/"
	// Full text for media is refused with a clear error naming the reason.
	rec := do("PUT", base+media.ID, `{"mode":"full_text"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "reference") {
		t.Fatalf("media full text: %d %s", rec.Code, rec.Body)
	}
	// Reference stays allowed for media, and the saved mode is unchanged.
	if rec := do("PUT", base+media.ID, `{"mode":"reference"}`); rec.Code != http.StatusOK {
		t.Fatalf("media reference: %d %s", rec.Code, rec.Body)
	}
	// A text file keeps both modes.
	if rec := do("PUT", base+text.ID, `{"mode":"full_text"}`); rec.Code != http.StatusOK {
		t.Fatalf("text full text: %d %s", rec.Code, rec.Body)
	}
	list := do("GET", "/api/workspaces/"+workspace.ID+"/library-context", "")
	var got struct {
		Files []library.WorkspaceFile `json:"files"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &got); err != nil || list.Code != http.StatusOK || len(got.Files) != 2 {
		t.Fatalf("list: %d %s (%v)", list.Code, list.Body, err)
	}
	modes := map[string]library.ContextMode{}
	for _, f := range got.Files {
		modes[f.ID] = f.Mode
	}
	if modes[media.ID] != library.ContextReference || modes[text.ID] != library.ContextFullText {
		t.Fatalf("saved modes: %v", modes)
	}
}
