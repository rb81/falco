// Tests for the backup endpoints: listing, creating a one-time archive,
// downloading it, deleting it and the unavailable dependency.
package web

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/backup"
)

// backupTestService builds a Service over a real data directory with a real
// database and a master key that passes the strict key checks, with cheap
// key-derivation parameters so the test stays fast.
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
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t(x TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO t VALUES ('hello')`); err != nil {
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
	for _, path := range []string{"/api/backups"} {
		r := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != http.StatusNotImplemented {
			t.Errorf("GET %s without the dependency = %d, want 501", path, w.Code)
		}
	}
}
