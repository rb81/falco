// Tests for the memory endpoints: add, list, edit, weight, archive, restore,
// approve, delete, settings, and refusal of bad input.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// TestMemoryEditKeepsExpiryAndSource checks "keep" leaves the expiry and an
// owner edit leaves the source note alone.
func TestMemoryEditKeepsExpiryAndSource(t *testing.T) {
	s, m := memoryServer(t)
	_, body := memCall(m, "POST", "/api/memory", `{"title":"T","description":"D","expires":"90 days"}`)
	before := memoryExpiryOf(t, body)
	if code, body := memCall(m, "PUT", "/api/memory/1", `{"title":"T2","description":"D","expires":"keep"}`); code != 200 || memoryExpiryOf(t, body) != before {
		t.Fatalf("keep: %d %s", code, body)
	}
	got, err := s.d.Memory.Get(context.Background(), 1)
	if err != nil || got.Source != "Memory page" {
		t.Fatalf("source: %q %v", got.Source, err)
	}
	if _, err := s.d.Memory.Archive(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if code, body := memCall(m, "PUT", "/api/memory/1", `{"title":"T3","description":"D","expires":"forever"}`); code != 200 || !strings.Contains(body, `"status":"archived"`) {
		t.Fatalf("archived edit: %d %s", code, body)
	}
}

// TestMemoryOwnerEditPreservesAgentSource keeps the original provenance when
// an owner changes an agent-created memory through the page API.
func TestMemoryOwnerEditPreservesAgentSource(t *testing.T) {
	s, m := memoryServer(t)
	created, err := s.d.Memory.Add(context.Background(), memory.Input{
		Title: "Preference", Description: "Original wording", Source: "chat abc123",
	}, memory.Agent, memory.Active)
	if err != nil {
		t.Fatal(err)
	}
	code, body := memCall(m, "PUT", "/api/memory/"+strconv.FormatInt(created.ID, 10),
		`{"title":"Preference","description":"Corrected wording","expires":"keep"}`)
	if code != http.StatusOK || !strings.Contains(body, `"source":"chat abc123"`) {
		t.Fatalf("edit lost agent provenance: %d %s", code, body)
	}
}

// TestMemoryArchivedExpiredKeepExpiry checks a text-only edit of an expired
// archived memory via the page API can keep its old expiry with "keep", while
// restore still refuses until the expiry is renewed.
func TestMemoryArchivedExpiredKeepExpiry(t *testing.T) {
	s, m := memoryServer(t)
	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	s.d.Memory.Now = func() time.Time { return base }
	ends := base.Add(48 * time.Hour)
	saved, err := s.d.Memory.Add(context.Background(), memory.Input{Title: "Trip", Description: "Flight", ExpiresAt: &ends}, memory.Owner, memory.Active)
	if err != nil {
		t.Fatal(err)
	}
	s.d.Memory.Now = func() time.Time { return base.Add(72 * time.Hour) }
	if _, err := s.d.Memory.GetActive(context.Background(), saved.ID); err == nil {
		t.Fatal("expired memory should be archived")
	}
	code, body := memCall(m, "PUT", "/api/memory/1", `{"title":"Trip","description":"Flight moved","expires":"keep"}`)
	if code != 200 || !strings.Contains(body, `"status":"archived"`) {
		t.Fatalf("keep on archived: %d %s", code, body)
	}
	if code, _ = memCall(m, "POST", "/api/memory/1/restore", ``); code != 400 {
		t.Fatalf("restore before renewing: %d", code)
	}
}

// memoryExpiryOf pulls expires_at out of a reply.
func memoryExpiryOf(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Expires string `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Expires == "" {
		t.Fatalf("no expiry in %s", body)
	}
	return v.Expires
}
