// Tests for the memory endpoints: add, list, edit, weight, archive, restore,
// approve, delete, settings, and refusal of bad input.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/memory"
	"falco/internal/storage"
)

// memoryServer builds a Server with an empty memory bank.
func memoryServer(t *testing.T) (*Server, *http.ServeMux) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{d: Deps{Memory: memory.New(db, nil)}}
	m := http.NewServeMux()
	s.memoryRoutes(m)
	return s, m
}

// memCall sends a JSON request and returns the code and body.
func memCall(m *http.ServeMux, method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// TestMemoryLifecycle walks one memory through every owner action.
func TestMemoryLifecycle(t *testing.T) {
	_, m := memoryServer(t)
	code, body := memCall(m, "POST", "/api/memory", `{"title":"Tea","event":"Said so","description":"Owner prefers green tea","when_to_recall":"when ordering drinks","expires":"forever"}`)
	if code != 201 || !strings.Contains(body, `"status":"active"`) || !strings.Contains(body, `"origin":"owner"`) {
		t.Fatalf("add: %d %s", code, body)
	}
	steps := []struct{ method, path, body string }{
		{"PUT", "/api/memory/1", `{"title":"Tea","event":"Said so","description":"Prefers oolong","when_to_recall":"drinks","expires":"30 days"}`},
		{"PUT", "/api/memory/1/weight", `{"weight":1}`},
		{"POST", "/api/memory/1/archive", ``},
		{"POST", "/api/memory/1/restore", ``},
		{"PUT", "/api/memory/settings", `{"enabled":false,"suggestions":2}`},
	}
	for _, st := range steps {
		if code, body = memCall(m, st.method, st.path, st.body); code != 200 {
			t.Fatalf("%s %s: %d %s", st.method, st.path, code, body)
		}
	}
	if code, body = memCall(m, "GET", "/api/memory?status=active&q=oolong", ""); code != 200 || !strings.Contains(body, "oolong") || !strings.Contains(body, `"enabled":false`) || !strings.Contains(body, `"suggestions":2`) {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body = memCall(m, "GET", "/api/memory/1/versions", ""); code != 200 || !strings.Contains(body, "green tea") {
		t.Fatalf("versions: %d %s", code, body)
	}
	if code, _ = memCall(m, "DELETE", "/api/memory/1", ""); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = memCall(m, "GET", "/api/memory/1/versions", ""); code != 404 {
		t.Fatalf("deleted memory still found: %d", code)
	}
}

// TestMemoryRefusals checks bad input is refused with the right status.
func TestMemoryRefusals(t *testing.T) {
	_, m := memoryServer(t)
	cases := []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/memory", `{"title":"","description":"x"}`, 400},
		{"POST", "/api/memory", `{"title":"a","description":"b","expires":"yesterday"}`, 400},
		{"POST", "/api/memory", `{"title":"a","bogus":1}`, 400},
		{"PUT", "/api/memory/9", `{"title":"a","description":"b","event":"c","when_to_recall":"d"}`, 404},
		{"PUT", "/api/memory/1/weight", `{"weight":9}`, 400},
		{"PUT", "/api/memory/settings", `{"enabled":true,"suggestions":99}`, 400},
		{"POST", "/api/memory/1/explode", ``, 404},
		{"DELETE", "/api/memory/abc", ``, 404},
	}
	for _, c := range cases {
		if code, body := memCall(m, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s: got %d want %d (%s)", c.method, c.path, code, c.want, body)
		}
	}
}

// TestMemoryUnavailable checks a missing bank answers 404 rather than failing.
func TestMemoryUnavailable(t *testing.T) {
	s := &Server{}
	m := http.NewServeMux()
	s.memoryRoutes(m)
	if code, _ := memCall(m, "GET", "/api/memory", ""); code != 404 {
		t.Fatalf("got %d", code)
	}
}
