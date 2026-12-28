// Tests the Library API: upload, duplicate, errors, listing with usage and
// workspace filters, search, retagging, re-index and delete.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/library"
	"falco/internal/orchestrator"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
	"falco/internal/workspaces"
)

// libraryHarness returns a request helper over a real store.
func libraryHarness(t *testing.T) (func(method, path, body string) (int, map[string]any), *library.Store, string) {
	do, lib, _, w := libraryHarnessWS(t)
	return do, lib, w
}

// libraryHarnessWS is libraryHarness that also returns the workspace store.
func libraryHarnessWS(t *testing.T) (func(method, path, body string) (int, map[string]any), *library.Store, *workspaces.Store, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ws := workspaces.New(db)
	w, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(db)
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{DB: db, Workspaces: ws, Library: lib, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.libraryRoutes(mux)
	return func(method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == "PUT" {
			req.Header.Set("Content-Type", "application/json")
		}
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}, lib, ws, w.ID
}

// pagingModel satisfies the worker dependency without running a worker.
type pagingModel struct{}

// Next is unused by result and library search.
func (pagingModel) Next(context.Context, runner.Request) (runner.Turn, error) {
	return runner.Turn{}, nil
}

// pagingTools satisfies the worker dependency without running tools.
type pagingTools struct{}

// Call is unused by result and library search.
func (pagingTools) Call(context.Context, string, string, []byte) (string, error) {
	return "", nil
}

// pagingSearcher records the offset while running the real search.
type pagingSearcher struct {
	service *embed.Service
	offset  int
}

// SearchMode passes the browser's page to the embedding search service.
func (s *pagingSearcher) SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (embed.Page, error) {
	s.offset = offset
	return s.service.SearchMode(ctx, query, scope, kinds, offset, limit, mode)
}

// MeaningChunkIDs delegates semantic identifier lookup to the embedding service.
func (s *pagingSearcher) MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error) {
	return s.service.MeaningChunkIDs(ctx, query, scope, kinds)
}

// TestLibraryAPI follows a file through every endpoint.
func TestLibraryAPI(t *testing.T) {
	ctx := context.Background()
	do, lib, wid := libraryHarness(t)

	code, out := do("POST", "/api/library?name=notes.txt", "the avocet wades in shallow water")
	if code != 201 || out["duplicate"] != false {
		t.Fatalf("add: %d %v", code, out)
	}
	file := out["file"].(map[string]any)
	id := file["id"].(string)
	if file["status"] != "queued" || file["name"] != "notes.txt" {
		t.Fatalf("added: %v", file)
	}
	if code, out = do("POST", "/api/library?name=again.txt&workspace="+wid, "the avocet wades in shallow water"); code != 200 || out["duplicate"] != true || out["file"].(map[string]any)["id"] != id {
		t.Fatalf("duplicate: %d %v", code, out)
	}
	if code, _ = do("POST", "/api/library?name=x.bin", "\x7fELF\x00\x01\x02"); code != 415 {
		t.Fatalf("unsupported: %d", code)
	}
	if code, _ = do("POST", "/api/library?name=x.txt&workspace=nope", "hello there"); code != 404 {
		t.Fatalf("unknown workspace: %d", code)
	}
	if code, _ = do("POST", "/api/library?name=empty.txt", ""); code != 400 {
		t.Fatalf("empty: %d", code)
	}

	t.Run("SearchEndpointsDeepPages", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "search.db")
		ws, err := workers.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ws.Close() })
		rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 128, MaxBytes: 1024})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rs.Close() })
		db, err := storage.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		searcher := &pagingSearcher{service: embed.New(db, t.TempDir(), idleEngine{})}
		run, err := runner.New(ctx, ws, rs, pagingModel{}, pagingTools{}, 1, 3)
		if err != nil {
			t.Fatal(err)
		}
		gateway, err := orchestrator.New(ctx, ws, rs, run, orchestrator.Limits{MaxToolCalls: 20, MaxSeconds: 600}, orchestrator.WithSearch(searcher))
		if err != nil {
			t.Fatal(err)
		}
		lib := library.New(db)
		lib.SetSearcher(searcher)
		store := content.New(db)
		for i := 0; i < 405; i++ {
			if _, err := rs.Save(ctx, results.Input{TaskID: fmt.Sprintf("worker-%d", i), Text: "deepsearch"}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Save(ctx, content.Item{Kind: library.Kind, Ref: fmt.Sprintf("file-%d", i)}, "deepsearch"); err != nil {
				t.Fatal(err)
			}
		}
		red, err := redact.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		s := &Server{d: Deps{Library: lib, Gateway: gateway, Redactor: func() *redact.Redactor { return red }}}
		mux := http.NewServeMux()
		s.libraryRoutes(mux)
		s.taskRoutes(mux)
		for _, path := range []string{"/api/library/search?q=deepsearch&mode=keyword", "/api/results/search?q=deepsearch"} {
			for _, tc := range []struct {
				offset, count int
				more          bool
			}{{399, 4, true}, {403, 2, false}, {1048577, 0, false}} {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s&offset=%d&limit=4", path, tc.offset), nil)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				var page struct {
					Hits []json.RawMessage `json:"hits"`
					More bool              `json:"more"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK ||
					len(page.Hits) != tc.count || page.More != tc.more || searcher.offset != tc.offset {
					t.Fatalf("%s offset %d: status %d, page %+v, %v", path, tc.offset, rec.Code, page, err)
				}
			}
		}
	})

	if _, err := lib.Step(ctx); err != nil {
		t.Fatal(err)
	}
	code, out = do("GET", "/api/library", "")
	files := out["files"].([]any)
	if code != 200 || len(files) != 1 || out["files_total"].(float64) != 1 || out["quota"].(float64) != float64(library.DefaultQuota) || files[0].(map[string]any)["status"] != "ready" {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out = do("GET", "/api/library/search?q=avocet&mode=keyword", ""); code != 200 || len(out["hits"].([]any)) != 1 || out["untrusted"] != true {
		t.Fatalf("search: %d %v", code, out)
	}
	if code, _ = do("GET", "/api/library/search?q=", ""); code != 400 {
		t.Fatalf("empty search: %d", code)
	}

	if code, out = do("PUT", "/api/library/"+id, `{"workspaces":["`+wid+`"]}`); code != 200 || fileOf(out)["global"] != false || fileOf(out)["workspaces"].([]any)[0] != wid {
		t.Fatalf("tag: %d %v", code, out)
	}
	if code, _ = do("PUT", "/api/library/"+id, `{"workspaces":["missing"]}`); code != 404 {
		t.Fatalf("tag unknown workspace: %d", code)
	}
	if code, out = do("POST", "/api/library/"+id+"/reindex", ""); code != 200 || out["status"] != "queued" {
		t.Fatalf("reindex: %d %v", code, out)
	}
	if code, _ = do("POST", "/api/library/nope/reindex", ""); code != 404 {
		t.Fatalf("reindex unknown: %d", code)
	}
	if code, _ = do("DELETE", "/api/library/"+id, ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = do("DELETE", "/api/library/"+id, ""); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
}

// TestLibraryOriginal checks safe downloads and text previews of stored bytes.
func TestLibraryOriginal(t *testing.T) {
	_, lib, _ := libraryHarness(t)
	f, _, err := lib.Add(context.Background(), `report".txt`, []byte("<script>alert(1)</script>"), "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{Library: lib}}
	mux := http.NewServeMux()
	s.libraryRoutes(mux)
	request := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	path := "/api/library/" + f.ID + "/content"
	for _, tc := range []struct {
		path, contentType, disposition string
	}{
		{path, "application/octet-stream", "attachment"},
		{path + "?view=1", "text/plain; charset=utf-8", "inline"},
	} {
		r := request("GET", tc.path)
		if r.Code != http.StatusOK || r.Body.String() != "<script>alert(1)</script>" ||
			r.Header().Get("Content-Type") != tc.contentType ||
			!strings.HasPrefix(r.Header().Get("Content-Disposition"), tc.disposition+";") ||
			r.Header().Get("X-Content-Type-Options") != "nosniff" ||
			r.Header().Get("Content-Security-Policy") != artifactCSP ||
			r.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("original %s: %d %#v %q", tc.path, r.Code, r.Header(), r.Body.String())
		}
		_, params, err := mime.ParseMediaType(r.Header().Get("Content-Disposition"))
		if err != nil || params["filename"] != f.Name {
			t.Fatalf("filename: %q, %v", r.Header().Get("Content-Disposition"), err)
		}
	}
	pdf, _, err := lib.Add(context.Background(), "sample.pdf", []byte("%PDF-1.4\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if r := request("GET", "/api/library/"+pdf.ID+"/content?view=1"); r.Code != http.StatusOK ||
		r.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(r.Header().Get("Content-Disposition"), "inline;") {
		t.Fatalf("PDF preview: %d %#v", r.Code, r.Header())
	}
	if r := request("HEAD", path); r.Code != http.StatusOK || r.Body.Len() != 0 {
		t.Fatalf("HEAD: %d %q", r.Code, r.Body.String())
	}
	if r := request("GET", "/api/library/missing/content"); r.Code != http.StatusNotFound {
		t.Fatalf("missing file: %d", r.Code)
	}
}

// TestLibraryMediaPreview distinguishes an inline player response from a
// download and checks support for the byte ranges browsers use for seeking.
func TestLibraryMediaPreview(t *testing.T) {
	_, lib, _ := libraryHarness(t)
	s := &Server{d: Deps{Library: lib}}
	mux := http.NewServeMux()
	s.libraryRoutes(mux)
	for format, data := range map[string]string{
		"image/png": "\x89PNG\r\n\x1a\nabc",
		"audio/wav": "RIFF\x24\x00\x00\x00WAVEdata",
		"video/mp4": "\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp41",
	} {
		id, _, err := lib.Add(context.Background(), "sample", []byte(data), "")
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/library/" + id.ID + "/content"
		for _, tc := range []struct {
			path, contentType, disposition, byteRange, wantBody string
			status                                              int
		}{
			{path, "application/octet-stream", "attachment", "", data, http.StatusOK},
			{path + "?view=1", format, "inline", "", data, http.StatusOK},
			{path + "?view=1", format, "inline", "bytes=0-4", data[:5], http.StatusPartialContent},
		} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.byteRange != "" {
				r.Header.Set("Range", tc.byteRange)
			}
			mux.ServeHTTP(w, r)
			if w.Code != tc.status || w.Body.String() != tc.wantBody || w.Header().Get("Content-Type") != tc.contentType ||
				!strings.HasPrefix(w.Header().Get("Content-Disposition"), tc.disposition+";") ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != artifactCSP ||
				(tc.byteRange != "" && w.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-4/%d", len(data))) {
				t.Fatalf("%s %s: status %d, headers %v, body %q", format, tc.disposition, w.Code, w.Header(), w.Body.String())
			}
		}
	}
}

// TestLibraryUploadLimit checks the body cap that applies to uploads only.
func TestLibraryUploadLimit(t *testing.T) {
	if got := uploadBodyLimit("/api/library"); got != library.MaxFileBytes+1 {
		t.Fatalf("limit %d", got)
	}
	if got := uploadBodyLimit("/api/library/abc/reindex"); got != 0 {
		t.Fatalf("other library paths keep the small limit: %d", got)
	}
}

// TestLibraryListFilter checks that ?workspace= narrows the listing to one
// workspace's files or to the global ones, that a file can move between them
// with the tag endpoint, and that the unfiltered list still shows everything.
func TestLibraryListFilter(t *testing.T) {
	do, _, wid := libraryHarness(t)
	do("POST", "/api/library?name=global.txt", "a file for everyone")
	do("POST", "/api/library?name=work.txt&workspace="+wid, "a file for work only")
	names := func(query string) (string, float64, float64) {
		code, out := do("GET", "/api/library"+query, "")
		if code != 200 {
			t.Fatalf("list %q: %d %v", query, code, out)
		}
		var got []string
		for _, f := range out["files"].([]any) {
			got = append(got, f.(map[string]any)["name"].(string))
		}
		return strings.Join(got, ","), out["files_matching"].(float64), out["files_total"].(float64)
	}
	if got, matching, total := names("?workspace=" + wid); got != "work.txt" || matching != 1 || total != 2 {
		t.Fatalf("workspace filter: %q %v %v", got, matching, total)
	}
	if got, matching, _ := names("?workspace=global"); got != "global.txt" || matching != 1 {
		t.Fatalf("global filter: %q %v", got, matching)
	}
	if _, matching, _ := names("?workspace=0123456789abcdef0123456789abcdef"); matching != 0 {
		t.Fatalf("unknown workspace should list nothing, got %v", matching)
	}
	if _, matching, total := names(""); matching != 2 || total != 2 {
		t.Fatalf("unfiltered: %v %v", matching, total)
	}

	// Moving the global file into the workspace and back.
	_, out := do("GET", "/api/library?workspace=global", "")
	id := out["files"].([]any)[0].(map[string]any)["id"].(string)
	if code, _ := do("PUT", "/api/library/"+id, `{"workspaces":["`+wid+`"]}`); code != 200 {
		t.Fatal("move into workspace failed")
	}
	if got, _, _ := names("?workspace=" + wid); !strings.Contains(got, "global.txt") {
		t.Fatalf("moved file missing from workspace: %q", got)
	}
	if code, _ := do("PUT", "/api/library/"+id, `{"global":true}`); code != 200 {
		t.Fatal("move to global failed")
	}
	if got, _, _ := names("?workspace=global"); got != "global.txt" {
		t.Fatalf("file did not become global: %q", got)
	}
}

// fileOf returns the "file" object of a tag or upload answer.
func fileOf(out map[string]any) map[string]any {
	f, _ := out["file"].(map[string]any)
	return f
}

// TestLibraryMultiWorkspaceAPI checks tags on several workspaces: a duplicate
// upload adds a tag and reports it, the global rule, removing one tag, the
// last-tag choice (409, then delete or global), bad bodies, and that the file
// is listed under each of its workspaces while the space is counted once.
func TestLibraryMultiWorkspaceAPI(t *testing.T) {
	do, lib, ws, w1 := libraryHarnessWS(t)
	ctx := context.Background()
	second, err := ws.Create(ctx, "Second", "")
	if err != nil {
		t.Fatal(err)
	}
	w2 := second.ID
	code, out := do("POST", "/api/library?name=a.txt&workspace="+w1, "one file shared widely")
	if code != 201 || out["tags_changed"] != false {
		t.Fatalf("first upload: %d %v", code, out)
	}
	id := fileOf(out)["id"].(string)
	// The same bytes with another workspace add a tag and use no space.
	code, out = do("POST", "/api/library?name=copy.txt&workspace="+w2, "one file shared widely")
	if code != 200 || out["duplicate"] != true || out["tags_changed"] != true || len(fileOf(out)["workspaces"].([]any)) != 2 {
		t.Fatalf("duplicate with new workspace: %d %v", code, out)
	}
	if code, out = do("POST", "/api/library?name=copy.txt&workspace="+w2, "one file shared widely"); out["tags_changed"] != false {
		t.Fatalf("same workspace again: %d %v", code, out)
	}
	if u, _ := lib.Usage(ctx); u.Files != 1 || u.Bytes != int64(len("one file shared widely")) {
		t.Fatalf("space counted once: %+v", u)
	}
	count := func(query string) float64 {
		_, o := do("GET", "/api/library"+query, "")
		return o["files_matching"].(float64)
	}
	if count("?workspace="+w1) != 1 || count("?workspace="+w2) != 1 || count("?workspace=global") != 0 {
		t.Fatal("a file must be listed under each of its workspaces")
	}
	// A global request makes it global, and a later workspace request leaves it so.
	if _, out = do("POST", "/api/library?name=g.txt", "one file shared widely"); out["tags_changed"] != true || fileOf(out)["global"] != true {
		t.Fatalf("global upload: %v", out)
	}
	if _, out = do("POST", "/api/library?name=g.txt&workspace="+w1, "one file shared widely"); out["tags_changed"] != false || fileOf(out)["global"] != true {
		t.Fatalf("workspace upload of a global file: %v", out)
	}
	do("PUT", "/api/library/"+id, `{"workspaces":["`+w1+`","`+w2+`"]}`)
	// Removing one tag keeps the file; removing the last needs a choice.
	if code, out = do("PUT", "/api/library/"+id, `{"remove_workspace":"`+w1+`"}`); code != 200 || len(fileOf(out)["workspaces"].([]any)) != 1 {
		t.Fatalf("remove one: %d %v", code, out)
	}
	if code, out = do("PUT", "/api/library/"+id, `{"remove_workspace":"`+w2+`"}`); code != 409 || !strings.Contains(out["error"].(string), "when_last") {
		t.Fatalf("last tag without choice: %d %v", code, out)
	}
	if f, err := lib.Get(ctx, id); err != nil || len(f.Workspaces) != 1 {
		t.Fatalf("refused removal must change nothing: %+v %v", f, err)
	}
	if code, _ = do("PUT", "/api/library/"+id, `{"remove_workspace":"`+w2+`","when_last":"maybe"}`); code != 400 {
		t.Fatalf("bad choice: %d", code)
	}
	if code, out = do("PUT", "/api/library/"+id, `{"remove_workspace":"`+w2+`","when_last":"global"}`); code != 200 || fileOf(out)["global"] != true {
		t.Fatalf("last tag to global: %d %v", code, out)
	}
	do("PUT", "/api/library/"+id, `{"workspaces":["`+w1+`"]}`)
	if code, out = do("PUT", "/api/library/"+id, `{"remove_workspace":"`+w1+`","when_last":"delete"}`); code != 200 || out["deleted"] != true {
		t.Fatalf("last tag delete: %d %v", code, out)
	}
	if _, err := lib.Get(ctx, id); err == nil {
		t.Fatal("file should be deleted")
	}
	// Body checks.
	for _, body := range []string{`{}`, `{"global":true,"workspaces":[]}`, `{"workspaces":[],"when_last":"delete"}`} {
		if code, _ = do("PUT", "/api/library/"+id, body); code != 400 {
			t.Fatalf("body %s: %d", body, code)
		}
	}
}

// TestLibraryDeletionRequests checks the owner can approve or reject the
// agent's deletion requests, that approving removes the file, and that the
// listing marks who added each file.
func TestLibraryDeletionRequests(t *testing.T) {
	ctx := context.Background()
	do, lib, _ := libraryHarness(t)
	code, out := do("POST", "/api/library?name=mine.txt", "the owner's own words")
	if code != 201 {
		t.Fatalf("add: %d %v", code, out)
	}
	file := out["file"].(map[string]any)
	if file["author"] != "user" {
		t.Fatalf("author: %v", file)
	}
	id := file["id"].(string)
	_, _, err := lib.AddForAgent(ctx, "draft", "the agent's draft")
	if err != nil {
		t.Fatal(err)
	}
	if code, out = do("GET", "/api/library", ""); code != 200 || !strings.Contains(fmt.Sprint(out["files"]), "map[") || !strings.Contains(fmt.Sprint(out["files"]), "author:agent") {
		t.Fatalf("list lacks author: %d %v", code, out)
	}
	res, err := lib.DeleteForAgent(ctx, id)
	if err != nil || res.Request == nil {
		t.Fatalf("request: %+v %v", res, err)
	}
	code, out = do("GET", "/api/library-deletions?status=pending", "")
	reqs, _ := out["requests"].([]any)
	if code != 200 || len(reqs) != 1 || !strings.Contains(fmt.Sprint(reqs[0]), "mine.txt") {
		t.Fatalf("pending: %d %v", code, out)
	}
	path := fmt.Sprintf("/api/library-deletions/%d/", res.Request.ID)
	if code, _ = do("POST", path+"reject", ""); code != 204 {
		t.Fatalf("reject: %d", code)
	}
	if _, err := lib.Get(ctx, id); err != nil {
		t.Fatalf("rejected request removed the file: %v", err)
	}
	if code, _ = do("POST", path+"approve", ""); code != 404 {
		t.Fatalf("decided request approved again: %d", code)
	}
	res, _ = lib.DeleteForAgent(ctx, id)
	if code, _ = do("POST", fmt.Sprintf("/api/library-deletions/%d/approve", res.Request.ID), ""); code != 204 {
		t.Fatalf("approve: %d", code)
	}
	if _, err := lib.Get(ctx, id); err == nil {
		t.Fatal("approved request kept the file")
	}
	if code, _ = do("POST", "/api/library-deletions/x/approve", ""); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
}
