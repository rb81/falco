// Tests for the backup endpoints: listing, creating a one-time archive,
// downloading it, deleting it and the unavailable dependency.
package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/backup"
	"falco/internal/storage"
)

// backupTestService builds a Service over a real data directory with a real
// migrated database and a master key that passes the strict key checks, with
// cheap key-derivation parameters so the test stays fast.
func backupTestService(t *testing.T) *backup.Service {
	t.Helper()
	dataDir := t.TempDir()
	keys := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(context.Background(), filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := backup.New(db, dataDir)
	svc.Options = backup.Options{ArgonTime: 1, ArgonMemory: 8 * 1024, ArgonThreads: 1}
	return svc
}

// backupTestServer returns a Server with only the backup dependency wired and
// its routes on a fresh mux, plus helpers to call them.
func backupTestServer(t *testing.T, svc *backup.Service) (*http.ServeMux, func(method, path, body string) (int, map[string]any, http.Header)) {
	t.Helper()
	s := &Server{d: Deps{Backups: svc}}
	m := http.NewServeMux()
	s.backupRoutes(m)
	call := func(method, path, body string) (int, map[string]any, http.Header) {
		t.Helper()
		var rdr *strings.Reader
		if body == "" {
			rdr = strings.NewReader("")
		} else {
			rdr = strings.NewReader(body)
		}
		r := httptest.NewRequest(method, path, rdr)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		var parsed map[string]any
		if ct := w.Header().Get("Content-Type"); strings.Contains(ct, "application/json") && w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("%s %s: bad json: %v", method, path, err)
			}
		}
		return w.Code, parsed, w.Header()
	}
	return m, call
}

func TestBackupEndpoints(t *testing.T) {
	svc := backupTestService(t)
	_, call := backupTestServer(t, svc)

	// Empty list.
	code, body, _ := call("GET", "/api/backups", "")
	if code != 200 || len(body["backups"].([]any)) != 0 {
		t.Fatalf("GET empty = %d %v", code, body)
	}

	// A short passphrase is refused with a readable error.
	code, body, _ = call("POST", "/api/backups", `{"passphrase":"short"}`)
	if code != 400 || !strings.Contains(body["error"].(string), "12") {
		t.Fatalf("POST short passphrase = %d %v", code, body)
	}

	// A one-time archive is created and listed with its expiry.
	code, body, _ = call("POST", "/api/backups", `{"passphrase":"correct horse battery staple"}`)
	if code != 201 {
		t.Fatalf("POST = %d %v", code, body)
	}
	row := body["backup"].(map[string]any)
	name, _ := row["name"].(string)
	if name == "" || row["one_time"] != true || row["expires"] == nil {
		t.Fatalf("created row = %v", row)
	}
	code, body, _ = call("GET", "/api/backups", "")
	list := body["backups"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("GET after create = %d %v", code, body)
	}

	// The download serves the archive bytes as an attachment.
	code, _, hdr := call("GET", "/api/backups/"+name+"/download", "")
	if code != 200 {
		t.Fatalf("download = %d", code)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, name) {
		t.Errorf("Content-Disposition = %q", cd)
	}

	// A name that does not parse cannot traverse.
	code, _, _ = call("GET", "/api/backups/..%2F..%2Fetc%2Fpasswd/download", "")
	if code != 404 {
		t.Errorf("download with traversal name = %d, want 404", code)
	}

	// Delete removes it; a second delete is a 404.
	code, _, _ = call("DELETE", "/api/backups/"+name, "")
	if code != 204 {
		t.Fatalf("DELETE = %d", code)
	}
	code, _, _ = call("DELETE", "/api/backups/"+name, "")
	if code != 404 {
		t.Errorf("second DELETE = %d, want 404", code)
	}
	code, body, _ = call("GET", "/api/backups", "")
	if code != 200 || len(body["backups"].([]any)) != 0 {
		t.Errorf("GET after delete = %d %v", code, body)
	}
}

func TestBackupDownloadServesArchiveBytes(t *testing.T) {
	svc := backupTestService(t)
	m, _ := backupTestServer(t, svc)
	info, err := svc.Create(context.Background(), true, "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/backups/"+info.Name+"/download", nil)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("download = %d", w.Code)
	}
	if !strings.HasPrefix(w.Body.String(), "FALCO-BACKUP") {
		t.Errorf("downloaded bytes do not start with the archive magic")
	}
	if err := svc.Verify(info.Name, "correct horse battery staple"); err != nil {
		t.Errorf("created archive does not verify: %v", err)
	}
}

func TestBackupUnavailable(t *testing.T) {
	s := &Server{d: Deps{}}
	m := http.NewServeMux()
	s.backupRoutes(m)
	for _, path := range []string{"/api/backups", "/api/backups/schedule"} {
		r := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != http.StatusNotImplemented {
			t.Errorf("GET %s without the dependency = %d, want 501", path, w.Code)
		}
	}
}

func TestBackupScheduleEndpoints(t *testing.T) {
	svc := backupTestService(t)
	_, call := backupTestServer(t, svc)

	// A fresh installation answers the defaults.
	code, body, _ := call("GET", "/api/backups/schedule", "")
	if code != 200 {
		t.Fatalf("GET schedule = %d %v", code, body)
	}
	sch := body["schedule"].(map[string]any)
	if sch["enabled"] != false || sch["interval"] != "daily" || sch["retention"] != float64(7) || sch["passphrase_set"] != false {
		t.Fatalf("default schedule = %v", sch)
	}

	// Switching on without a passphrase is refused.
	code, body, _ = call("PUT", "/api/backups/schedule", `{"enabled":true,"interval":"daily","retention":7}`)
	if code != 400 {
		t.Fatalf("PUT enable without passphrase = %d %v", code, body)
	}
	// A short passphrase is refused.
	code, body, _ = call("PUT", "/api/backups/schedule", `{"enabled":true,"interval":"daily","retention":7,"passphrase":"short"}`)
	if code != 400 || !strings.Contains(body["error"].(string), "12") {
		t.Fatalf("PUT short passphrase = %d %v", code, body)
	}
	// A bad interval and a bad retention are refused.
	code, _, _ = call("PUT", "/api/backups/schedule", `{"enabled":false,"interval":"hourly","retention":7}`)
	if code != 400 {
		t.Errorf("PUT bad interval = %d, want 400", code)
	}
	code, _, _ = call("PUT", "/api/backups/schedule", `{"enabled":false,"interval":"daily","retention":0}`)
	if code != 400 {
		t.Errorf("PUT bad retention = %d, want 400", code)
	}

	// A valid enable saves and reports the passphrase on file.
	code, body, _ = call("PUT", "/api/backups/schedule", `{"enabled":true,"interval":"weekly","retention":5,"passphrase":"correct horse battery staple"}`)
	if code != 200 {
		t.Fatalf("PUT enable = %d %v", code, body)
	}
	sch = body["schedule"].(map[string]any)
	if sch["enabled"] != true || sch["interval"] != "weekly" || sch["retention"] != float64(5) || sch["passphrase_set"] != true {
		t.Fatalf("saved schedule = %v", sch)
	}
	if !svc.PassphraseSet() {
		t.Error("passphrase file missing after enable")
	}

	// Saving without a passphrase keeps the one on file.
	code, body, _ = call("PUT", "/api/backups/schedule", `{"enabled":true,"interval":"daily","retention":7}`)
	if code != 200 || body["schedule"].(map[string]any)["passphrase_set"] != true {
		t.Fatalf("PUT keep passphrase = %d %v", code, body)
	}

	// Disabling removes the passphrase file.
	code, body, _ = call("PUT", "/api/backups/schedule", `{"enabled":false,"interval":"daily","retention":7}`)
	if code != 200 || body["schedule"].(map[string]any)["passphrase_set"] != false {
		t.Fatalf("PUT disable = %d %v", code, body)
	}
	if svc.PassphraseSet() {
		t.Error("passphrase file still present after disable")
	}
}

func TestRestoreStoredEndpoint(t *testing.T) {
	svc := backupTestService(t)
	_, call := backupTestServer(t, svc)
	const pass = "correct horse battery staple"

	info, err := svc.Create(context.Background(), true, pass)
	if err != nil {
		t.Fatal(err)
	}

	// Nothing is staged yet.
	code, body, _ := call("GET", "/api/backups/restore", "")
	if code != 200 || body["staged"] != false {
		t.Fatalf("GET restore state = %d %v", code, body)
	}

	// A wrong passphrase is refused and stages nothing.
	code, body, _ = call("POST", "/api/backups/"+info.Name+"/restore", `{"passphrase":"wrong passphrase entirely"}`)
	if code != 400 || body["error"] != "wrong passphrase" {
		t.Fatalf("POST restore wrong passphrase = %d %v", code, body)
	}
	code, body, _ = call("GET", "/api/backups/restore", "")
	if body["staged"] != false {
		t.Fatalf("a failed restore staged something: %v", body)
	}

	// The right passphrase stages the archive.
	code, body, _ = call("POST", "/api/backups/"+info.Name+"/restore", `{"passphrase":"`+pass+`"}`)
	if code != 200 || body["staged"] != true {
		t.Fatalf("POST restore = %d %v", code, body)
	}
	code, body, _ = call("GET", "/api/backups/restore", "")
	if code != 200 || body["staged"] != true || body["name"] == "" {
		t.Fatalf("GET restore state after staging = %d %v", code, body)
	}

	// An unknown archive is a 404.
	code, _, _ = call("POST", "/api/backups/falco-backup-once-20200101-000000.falco-backup/restore", `{"passphrase":"`+pass+`"}`)
	if code != 404 {
		t.Errorf("POST restore unknown archive = %d, want 404", code)
	}
}

// multipartBody builds a restore upload body with the given parts.
func multipartBody(t *testing.T, fields map[string]string, fileName string, fileContent []byte) (string, string) {
	t.Helper()
	var buf strings.Builder
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if fileName != "" {
		part, err := w.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(fileContent); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), buf.String()
}

func TestRestoreUploadEndpoint(t *testing.T) {
	svc := backupTestService(t)
	m, _ := backupTestServer(t, svc)
	const pass = "correct horse battery staple"

	info, err := svc.Create(context.Background(), true, pass)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(filepath.Join(svc.Dir(), info.Name))
	if err != nil {
		t.Fatal(err)
	}

	post := func(contentType, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/backups/restore", strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		var parsed map[string]any
		if w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("bad json: %v", err)
			}
		}
		return w.Code, parsed
	}

	// A valid upload stages the archive.
	ct, body := multipartBody(t, map[string]string{"passphrase": pass}, info.Name, archive)
	code, parsed := post(ct, body)
	if code != 200 || parsed["staged"] != true {
		t.Fatalf("POST upload = %d %v", code, parsed)
	}
	if _, ok := svc.StagedRestore(); !ok {
		t.Error("upload did not stage a restore")
	}

	// A wrong passphrase is refused.
	ct, body = multipartBody(t, map[string]string{"passphrase": "wrong passphrase entirely"}, info.Name, archive)
	code, parsed = post(ct, body)
	if code != 400 || parsed["error"] != "wrong passphrase" {
		t.Errorf("POST upload wrong passphrase = %d %v", code, parsed)
	}

	// An unknown part is refused.
	ct, body = multipartBody(t, map[string]string{"passphrase": pass, "extra": "x"}, info.Name, archive)
	code, _ = post(ct, body)
	if code != 400 {
		t.Errorf("POST upload with unknown part = %d, want 400", code)
	}

	// No file at all is refused.
	ct, body = multipartBody(t, map[string]string{"passphrase": pass}, "", nil)
	code, _ = post(ct, body)
	if code != 400 {
		t.Errorf("POST upload without a file = %d, want 400", code)
	}
}

// TestBackupDownloadMediaFetch checks the marker-less download link is allowed
// only for a same-origin GET of exactly one archive, so the plain download
// link on the Backup page works while cross-site, non-GET and malformed
// requests stay refused (they would otherwise get 403 from the session gate).
func TestBackupDownloadMediaFetch(t *testing.T) {
	s := &Server{}
	name := "falco-backup-once-20261225-143058.falco-backup"
	req := func(method, path, site string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Sec-Fetch-Site", site)
		return r
	}
	ok := req("GET", "/api/backups/"+name+"/download", "same-origin")
	cross := req("GET", "/api/backups/"+name+"/download", "cross-site")
	del := req("DELETE", "/api/backups/"+name+"/download", "same-origin")
	nested := req("GET", "/api/backups/a/b/download", "same-origin")
	empty := req("GET", "/api/backups//download", "same-origin")
	other := req("GET", "/api/backups/schedule", "same-origin")
	if !s.mediaFetch(ok) {
		t.Error("same-origin GET download link refused")
	}
	for label, r := range map[string]*http.Request{"cross-site": cross, "DELETE": del, "nested path": nested, "empty name": empty, "other route": other} {
		if s.mediaFetch(r) {
			t.Errorf("%s request allowed as a media fetch", label)
		}
	}
}

// TestBackupDownloadThroughGate proves the plain download link works end to
// end through the session gate: a same-origin GET with the session cookie but
// no marker header serves the archive, while a cross-site request, a missing
// cookie and a state-changing request without CSRF stay refused.
func TestBackupDownloadThroughGate(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	keys := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := backup.New(db, dataDir)
	svc.Options = backup.Options{ArgonTime: 1, ArgonMemory: 8 * 1024, ArgonThreads: 1}
	info, err := svc.Create(ctx, true, "correct horse battery staple")
	if err != nil {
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
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Backups: svc, Auth: authStore}}
	mux := http.NewServeMux()
	s.backupRoutes(mux)
	handler := s.requireSession(mux)

	get := func(path, site string, withCookie, marker bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Sec-Fetch-Site", site)
		if marker {
			req.Header.Set("X-Falco-Request", "1")
		}
		if withCookie {
			req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	path := "/api/backups/" + info.Name + "/download"

	// The plain link: no marker header, same-origin, signed in.
	rec := get(path, "same-origin", true, false)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "FALCO-BACKUP") {
		t.Fatalf("plain download link = %d, want 200 with archive bytes", rec.Code)
	}
	// The regular API client path still works.
	if rec := get(path, "same-origin", true, true); rec.Code != 200 {
		t.Fatalf("marker-header download = %d, want 200", rec.Code)
	}
	// Cross-site and signed-out requests stay refused.
	if rec := get(path, "cross-site", true, false); rec.Code != 403 {
		t.Errorf("cross-site download = %d, want 403", rec.Code)
	}
	if rec := get(path, "same-origin", false, false); rec.Code != 401 {
		t.Errorf("signed-out download = %d, want 401", rec.Code)
	}
	// A state-changing request without the CSRF token stays refused.
	del := httptest.NewRequest("DELETE", "/api/backups/"+info.Name, nil)
	del.Header.Set("Sec-Fetch-Site", "same-origin")
	del.Header.Set("X-Falco-Request", "1")
	del.Header.Set("Origin", s.origin)
	del.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	recDel := httptest.NewRecorder()
	handler.ServeHTTP(recDel, del)
	if recDel.Code != 403 {
		t.Errorf("DELETE without CSRF = %d, want 403", recDel.Code)
	}
}
