// Tests for the version endpoint: it reports the configured release version,
// defaults to "dev" when the configuration names none, and sits behind the
// session gate like every other /api read.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/storage"
)

// TestVersionEndpoint checks the endpoint answers 200 with the configured
// version string.
func TestVersionEndpoint(t *testing.T) {
	s := &Server{cfg: Config{Version: "1.2.3"}}
	m := http.NewServeMux()
	s.versionRoutes(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/api/version", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/version = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"version":"1.2.3"`) {
		t.Errorf("reply does not carry the configured version: %s", w.Body.String())
	}
}

// TestVersionDefault checks an unconfigured version — a development build or
// a hand-built Config — is reported as "dev".
func TestVersionDefault(t *testing.T) {
	s := &Server{cfg: Config{}}
	m := http.NewServeMux()
	s.versionRoutes(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/api/version", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/version = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"version":"dev"`) {
		t.Errorf("unconfigured version is not reported as dev: %s", w.Body.String())
	}
}

// TestVersionGate checks the endpoint sits behind the session gate like every
// other /api read: a signed-in same-origin request is answered, and a request
// without a session cookie is refused.
func TestVersionGate(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: Config{Version: "1.2.3", MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Auth: authStore}}
	m := http.NewServeMux()
	s.versionRoutes(m)
	handler := s.requireSession(m)

	get := func(signedIn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/version", nil)
		r.Header.Set("X-Falco-Request", "1")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if signedIn {
			r.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := get(false); w.Code != http.StatusUnauthorized {
		t.Errorf("GET without a session = %d, want 401", w.Code)
	}
	if w := get(true); w.Code != http.StatusOK {
		t.Errorf("GET with a session = %d, want 200", w.Code)
	}
}
