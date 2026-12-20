// These tests exercise owner file endpoints through the session and CSRF gate.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
)

// ownerFilesFake records calls without depending on an unfinished backend.
type ownerFilesFake struct {
	calls   []string
	browse  OwnerFilePage
	roots   OwnerRetainedPage
	failure error
}

// ownerMutationsFake records scoped mutation requests.
type ownerMutationsFake struct {
	calls   [][]string
	failure error
}

// Move records the account, file, destination and optional replacement name.
func (f *ownerMutationsFake) Move(_ context.Context, account, file, destination, name string) error {
	f.calls = append(f.calls, []string{"move", account, file, destination, name})
	return f.failure
}

// Delete records the account and file.
func (f *ownerMutationsFake) Delete(_ context.Context, account, file string) error {
	f.calls = append(f.calls, []string{"delete", account, file})
	return f.failure
}

// Browse returns a test page.
func (f *ownerFilesFake) Browse(_ context.Context, _, _, _ string, _ int) (OwnerFilePage, error) {
	f.calls = append(f.calls, "browse")
	return f.browse, f.failure
}

// Upload records a bounded upload.
func (f *ownerFilesFake) Upload(_ context.Context, _, _, name string, _ []byte) (OwnerFile, error) {
	f.calls = append(f.calls, "upload")
	return OwnerFile{ID: "file1", Name: name, Kind: "file"}, f.failure
}

// Download returns an example binary snapshot.
func (f *ownerFilesFake) Download(_ context.Context, _, _ string) (OwnerDownload, error) {
	f.calls = append(f.calls, "download")
	return OwnerDownload{Name: "example.bin", Data: []byte{0, 1, 2}}, f.failure
}

// Retained returns test root metadata.
func (f *ownerFilesFake) Retained(_ context.Context, _ string, _ int) (OwnerRetainedPage, error) {
	f.calls = append(f.calls, "retained")
	return f.roots, f.failure
}

// Recover records a recovery request.
func (f *ownerFilesFake) Recover(_ context.Context, _, _ string) error {
	f.calls = append(f.calls, "recover")
	return f.failure
}

// Cleanup records a queued cleanup request.
func (f *ownerFilesFake) Cleanup(_ context.Context, _ string) error {
	f.calls = append(f.calls, "cleanup")
	return f.failure
}

// ownerFilesFixture prepares an approved account and a real session gate.
func ownerFilesFixture(t *testing.T, backend OwnerFiles) (*Server, *plugins.Store, http.Handler, string) {
	t.Helper()
	ctx := t.Context()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	const source = `/*
---
id: sample-files
name: Sample files
version: 1.0.0
adapter: files
purpose: Test files.
permissions:
  helpers: [log]
---
*/
export default {};`
	if _, err := store.InstallBuiltIn(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "one", PluginID: "sample-files", PluginVersion: "1.0.0",
		Name: "One", Enabled: true, Deletable: true, Access: "read", ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		fileTransfers: make(chan struct{}, 2), d: Deps{Plugins: store, Auth: authStore, OwnerFiles: backend, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.ownerFileRoutes(mux)
	return s, store, s.requireSession(mux), token
}

// ownerRequest sends one authenticated request using the regular API headers.
func ownerRequest(s *Server, h http.Handler, token, method, path, body, contentType string, csrf bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	}
	if csrf {
		req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// requireOwnerStatus checks a sanitized HTTP result.
func requireOwnerStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
}

// TestOwnerFilesGateAndTransfers tests authentication, shared access and downloads.
func TestOwnerFilesGateAndTransfers(t *testing.T) {
	fake := &ownerFilesFake{browse: OwnerFilePage{Items: []OwnerFile{{ID: "file1", Name: "example.bin", Kind: "file"}}, NextCursor: "next"}}
	s, store, handler, token := ownerFilesFixture(t, fake)
	call := func(method, path, body, content string, session, csrf bool) *httptest.ResponseRecorder {
		tok := ""
		if session {
			tok = token
		}
		return ownerRequest(s, handler, tok, method, path, body, content, csrf)
	}
	requireOwnerStatus(t, call("GET", "/api/owner-files/one/browse", "", "", false, false), 401)
	wrongOrigin := httptest.NewRequest("GET", "/api/owner-files/one/browse", nil)
	wrongOrigin.Header.Set("X-Falco-Request", "1")
	wrongOrigin.Header.Set("Origin", "http://other.example")
	wrongOrigin.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, wrongOrigin)
	requireOwnerStatus(t, denied, 403)
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=a", "abc", "application/octet-stream", true, false), 403)
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=a", "abc", "application/octet-stream", true, true), 403)
	if len(fake.calls) != 0 {
		t.Fatalf("denied call reached backend: %v", fake.calls)
	}
	requireOwnerStatus(t, call("GET", "/api/owner-files/one/browse?folder_id=../bad", "", "", true, false), 400)
	list := call("GET", "/api/owner-files/one/browse?limit=1", "", "", true, false)
	requireOwnerStatus(t, list, 200)
	if !strings.Contains(list.Body.String(), `"next_cursor":"next"`) || strings.Contains(list.Body.String(), "locator") {
		t.Fatalf("invalid public page: %s", list.Body)
	}
	if err := store.SetAccess(t.Context(), "one", "read_write"); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=..%2Fbad", "abc", "application/octet-stream", true, true), 400)
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=a", "abc", "text/plain", true, true), 415)
	large := httptest.NewRequest("POST", "/api/owner-files/one/upload?name=a", strings.NewReader("a"))
	large.ContentLength = ownerTransferLimit + 1
	large.Header.Set("X-Falco-Request", "1")
	large.Header.Set("Origin", s.origin)
	large.Header.Set("Content-Type", "application/octet-stream")
	large.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	large.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	tooLarge := httptest.NewRecorder()
	handler.ServeHTTP(tooLarge, large)
	requireOwnerStatus(t, tooLarge, 413)
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=a", "abc", "application/octet-stream", true, true), 201)
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=large", strings.Repeat("x", 65<<10), "application/octet-stream", true, true), 201)
	s.fileTransfers <- struct{}{}
	s.fileTransfers <- struct{}{}
	requireOwnerStatus(t, call("POST", "/api/owner-files/one/upload?name=a", "abc", "application/octet-stream", true, true), 503)
	<-s.fileTransfers
	<-s.fileTransfers
	download := call("GET", "/api/owner-files/one/download/file1", "", "", true, false)
	requireOwnerStatus(t, download, 200)
	if download.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(download.Header().Get("Content-Disposition"), "attachment") ||
		download.Header().Get("X-Content-Type-Options") != "nosniff" || download.Body.Len() != 3 {
		t.Fatalf("unsafe download headers: %v", download.Header())
	}
	if err := store.SetEnabled(t.Context(), "one", false); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call("GET", "/api/owner-files/one/browse", "", "", true, false), 409)
}

// TestRetainedOwnerActions tests explicit confirmation and plugin-independent listing.
func TestRetainedOwnerActions(t *testing.T) {
	fake := &ownerFilesFake{roots: OwnerRetainedPage{Items: []OwnerRetainedRoot{{ID: "root1", Label: "Preserved", State: "retained"}}}}
	s, store, handler, token := ownerFilesFixture(t, fake)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, method, path, body, "application/json", true)
	}
	requireOwnerStatus(t, call("GET", "/api/managed-files/retained", ""), 200)
	requireOwnerStatus(t, call("POST", "/api/managed-files/retained/root1/cleanup", `{"confirm":false}`), 400)
	requireOwnerStatus(t, call("POST", "/api/managed-files/retained/root1/recover", `{"instance_id":"one"}`), 403)
	if err := store.SetAccess(t.Context(), "one", "read_write"); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call("POST", "/api/managed-files/retained/root1/recover", `{"instance_id":"one"}`), 204)
	cleanup := call("POST", "/api/managed-files/retained/root1/cleanup", `{"confirm":true}`)
	requireOwnerStatus(t, cleanup, 202)
	if !strings.Contains(cleanup.Body.String(), `"cleanup_pending"`) {
		t.Fatalf("cleanup reported incorrect state: %s", cleanup.Body)
	}
	if err := store.DeleteInstance(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	if err := store.Uninstall(t.Context(), "sample-files"); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call("GET", "/api/managed-files/retained", ""), 200)
}

// TestOwnerUnavailableAndUnsafeResults ensures failures do not expose private paths.
func TestOwnerUnavailableAndUnsafeResults(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	rec := ownerRequest(s, handler, token, "GET", "/api/managed-files/retained", "", "", false)
	requireOwnerStatus(t, rec, 501)
	fake := &ownerFilesFake{failure: errors.New("private backend detail")}
	s.d.OwnerFiles = fake
	rec = ownerRequest(s, handler, token, "GET", "/api/owner-files/one/browse", "", "", false)
	requireOwnerStatus(t, rec, 502)
	if strings.Contains(rec.Body.String(), "private backend detail") {
		t.Fatal("backend error was exposed")
	}
	fake.failure = nil
	fake.browse = OwnerFilePage{Items: []OwnerFile{{ID: "file1", Name: "../private", Kind: "file"}}}
	rec = ownerRequest(s, handler, token, "GET", "/api/owner-files/one/browse", "", "", false)
	requireOwnerStatus(t, rec, 502)
	fake.browse = OwnerFilePage{Items: []OwnerFile{{ID: "file1", Name: "safe", Kind: "file"}}, NextCursor: "same"}
	rec = ownerRequest(s, handler, token, "GET", "/api/owner-files/one/browse?cursor=same", "", "", false)
	requireOwnerStatus(t, rec, 502)
	fake.failure = ErrOwnerUncertain
	rec = ownerRequest(s, handler, token, "POST", "/api/managed-files/retained/root1/cleanup", `{"confirm":true}`, "application/json", true)
	requireOwnerStatus(t, rec, 409)
}

// TestOwnerFileMutations checks session, access, confirmation and scoped arguments.
func TestOwnerFileMutations(t *testing.T) {
	s, store, handler, token := ownerFilesFixture(t, nil)
	f := &ownerMutationsFake{}
	s.d.OwnerFileMutations = f
	move := "/api/owner-files/one/move/file1"
	deletePath := "/api/owner-files/one/delete/file1"
	body := `{"destination_folder_id":"folder1","name":"renamed.txt"}`
	call := func(path, data string, session, csrf bool) *httptest.ResponseRecorder {
		tok := ""
		if session {
			tok = token
		}
		return ownerRequest(s, handler, tok, "POST", path, data, "application/json", csrf)
	}
	requireOwnerStatus(t, call(move, body, false, false), 401)
	requireOwnerStatus(t, call(move, body, true, false), 403)
	requireOwnerStatus(t, call(move, body, true, true), 403)
	requireOwnerStatus(t, call(deletePath, `{"confirm":true}`, true, true), 403)
	if len(f.calls) != 0 {
		t.Fatalf("denied requests reached backend: %v", f.calls)
	}
	if err := store.SetAccess(t.Context(), "one", "read_write"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		`{}`, `{"destination_folder_id":null}`, `{"destination_folder_id":"../bad"}`,
		`{"destination_folder_id":"","name":"../bad"}`, `{"destination_folder_id":"","name":"x","extra":true}`,
	} {
		requireOwnerStatus(t, call(move, invalid, true, true), 400)
	}
	requireOwnerStatus(t, call("/api/owner-files/one/move/bad.name", body, true, true), 404)
	requireOwnerStatus(t, call(deletePath, `{"confirm":false}`, true, true), 400)
	requireOwnerStatus(t, call(deletePath, `{"confirm":true}`, true, true), 403)
	requireOwnerStatus(t, call(move, body, true, true), 204)
	requireOwnerStatus(t, call(move, `{"destination_folder_id":"","name":""}`, true, true), 204)
	if len(f.calls) != 2 || strings.Join(f.calls[0], "|") != "move|one|file1|folder1|renamed.txt" ||
		strings.Join(f.calls[1], "|") != "move|one|file1||" {
		t.Fatalf("move arguments: %v", f.calls)
	}
	if err := store.SetAccess(t.Context(), "one", "full"); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call(deletePath, `{"confirm":true}`, true, true), 204)
	if len(f.calls) != 3 || strings.Join(f.calls[2], "|") != "delete|one|file1" {
		t.Fatalf("delete arguments: %v", f.calls)
	}
	if err := store.SetEnabled(t.Context(), "one", false); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call(deletePath, `{"confirm":true}`, true, true), 409)
	if len(f.calls) != 3 {
		t.Fatal("disabled account reached backend")
	}
}

// TestOwnerFileMutationsFailures preserves unsupported, stale and uncertain outcomes.
func TestOwnerFileMutationsFailures(t *testing.T) {
	s, store, handler, token := ownerFilesFixture(t, nil)
	if err := store.SetAccess(t.Context(), "one", "full"); err != nil {
		t.Fatal(err)
	}

	call := func(path, body string) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "POST", path, body, "application/json", true)
	}
	move := "/api/owner-files/one/move/file1"
	deletePath := "/api/owner-files/one/delete/file1"
	requireOwnerStatus(t, call(move, `{"destination_folder_id":""}`), 501)
	requireOwnerStatus(t, call(deletePath, `{"confirm":true}`), 501)
	f := &ownerMutationsFake{}
	s.d.OwnerFileMutations = f
	f.failure = ErrOwnerUncertain
	rec := call(move, `{"destination_folder_id":"folder1"}`)
	requireOwnerStatus(t, rec, 409)
	if !strings.Contains(rec.Body.String(), "uncertain") {
		t.Fatal("uncertain move did not warn against blind retry")
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{ErrOwnerUnsupported, 501}, {ErrOwnerNotFound, 404}, {ErrOwnerConflict, 409},
		{ErrOwnerUncertain, 409}, {ErrOwnerDenied, 403}, {errors.New("private backend detail"), 502},
	} {
		f.failure = tc.err
		rec := call(deletePath, `{"confirm":true}`)
		requireOwnerStatus(t, rec, tc.status)
		if strings.Contains(rec.Body.String(), "private backend detail") {
			t.Fatal("backend error was exposed")
		}
	}
}

// TestOwnerFileMutationAvailability returns version-bound status without exposing versions.
func TestOwnerFileMutationAvailability(t *testing.T) {
	fake := &ownerFilesFake{browse: OwnerFilePage{Items: []OwnerFile{
		{ID: "verified", Name: "verified.txt", Kind: "file", MutationAvailable: true},
		{ID: "unverified", Name: "unverified.txt", Kind: "file"},
		{ID: "folder", Name: "folder", Kind: "folder"},
	}}}
	s, _, handler, token := ownerFilesFixture(t, fake)
	call := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "GET", "/api/owner-files/one/browse", "", "", false)
	}
	rec := call()
	requireOwnerStatus(t, rec, http.StatusOK)
	var page OwnerFilePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || !page.Items[0].MutationAvailable ||
		page.Items[1].MutationAvailable || page.Items[2].MutationAvailable {
		t.Fatalf("unexpected mutation availability: %+v", page.Items)
	}
	if strings.Contains(rec.Body.String(), "version") || !strings.Contains(rec.Body.String(), `"mutation_available":false`) {
		t.Fatalf("unexpected public metadata: %s", rec.Body)
	}
	fake.browse.Items[2].MutationAvailable = true
	requireOwnerStatus(t, call(), http.StatusBadGateway)
}
