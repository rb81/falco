// Tests for the thoughts endpoints: the server must withhold thoughts while
// the setting is off and return them when it is on.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/orchestrator"
	"falco/internal/redact"
	"falco/internal/storage"
)

// thoughtServer returns a server over a fresh database holding one thought
// for turn 7 of conversation "c".
func thoughtServer(t *testing.T) *Server {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES ('c', 7, 'quiet musing', 'now')`); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{d: Deps{DB: db, Redactor: func() *redact.Redactor { return red }}}
}

// TestThoughtsHiddenUntilSettingOn checks the message list carries no thoughts
// while the setting is off and carries them once it is on.
func TestThoughtsHiddenUntilSettingOn(t *testing.T) {
	s := thoughtServer(t)
	ctx := context.Background()
	page := []orchestrator.ConversationMessage{{ID: 7, Kind: "assistant", Content: "hi"}}
	if got := s.toMessages(ctx, "c", page); got[0].Thoughts != "" {
		t.Fatalf("thoughts returned while off: %q", got[0].Thoughts)
	}
	if err := orchestrator.SetShowThoughts(ctx, s.d.DB, true); err != nil {
		t.Fatal(err)
	}
	if got := s.toMessages(ctx, "c", page); got[0].Thoughts != "quiet musing" {
		t.Fatalf("thoughts missing while on: %q", got[0].Thoughts)
	}
	if got := s.toMessages(ctx, "other", page); got[0].Thoughts != "" {
		t.Fatalf("thoughts leaked to another conversation: %q", got[0].Thoughts)
	}
}

// TestThoughtsSettingAndDeleteEndpoints checks the setting round trip and that
// the delete endpoint empties the store.
func TestThoughtsSettingAndDeleteEndpoints(t *testing.T) {
	s := thoughtServer(t)
	put := httptest.NewRequest("PUT", "/api/settings/thoughts", strings.NewReader(`{"show":true}`))
	put.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.putThoughts(w, put)
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.getThoughts(w, httptest.NewRequest("GET", "/api/settings/thoughts", nil))
	if !strings.Contains(w.Body.String(), `"show":true`) {
		t.Fatalf("get: %s", w.Body.String())
	}
	w = httptest.NewRecorder()
	s.deleteThoughts(w, httptest.NewRequest("DELETE", "/api/settings/thoughts", nil))
	var left int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM agent_thoughts`).Scan(&left); err != nil || left != 0 || w.Code != http.StatusOK {
		t.Fatalf("delete: %d left, status %d, %v", left, w.Code, err)
	}
}
