// Tests for the restart endpoint: unavailable without the dependency, answered
// and invoked when wired, and gated like every other state-changing request.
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

// TestRestartUnavailable checks the endpoint answers 501 when no restart
// callback is wired, like the other optional dependencies.
func TestRestartUnavailable(t *testing.T) {
	s := &Server{d: Deps{}}
	m := http.NewServeMux()
	s.restartRoutes(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("POST", "/api/restart", nil))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("POST /api/restart without dependency = %d, want 501", w.Code)
	}
}

// TestRestartEndpoint checks a wired restart is answered 200 and the callback
// runs once, after the reply is written.
func TestRestartEndpoint(t *testing.T) {
	called := 0
	s := &Server{d: Deps{Restart: func() { called++ }}}
	m := http.NewServeMux()
	s.restartRoutes(m)
	r := httptest.NewRequest("POST", "/api/restart", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/restart = %d, want 200", w.Code)
	}
	if called != 1 {
		t.Fatalf("restart callback ran %d times, want 1", called)
	}
	if !strings.Contains(w.Body.String(), `"restarting":true`) {
		t.Errorf("reply does not confirm the restart: %s", w.Body.String())
	}
}

// TestRestartGate checks the endpoint sits behind the session gate like every
// other mutation: a signed-in request with the CSRF token restarts, and the
// same request without the token is refused and never reaches the callback.
func TestRestartGate(t *testing.T) {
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
	called := 0
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Auth: authStore, Restart: func() { called++ }}}
	m := http.NewServeMux()
	s.restartRoutes(m)
	handler := s.requireSession(m)

	post := func(csrf bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/restart", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Falco-Request", "1")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		if csrf {
			r.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := post(false); w.Code != http.StatusForbidden {
		t.Errorf("POST without CSRF = %d, want 403", w.Code)
	}
	if called != 0 {
		t.Fatalf("restart callback ran without CSRF")
	}
	if w := post(true); w.Code != http.StatusOK {
		t.Errorf("POST with CSRF = %d, want 200", w.Code)
	}
	if called != 1 {
		t.Errorf("restart callback ran %d times, want 1", called)
	}
}
