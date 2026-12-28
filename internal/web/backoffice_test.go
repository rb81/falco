// Tests for the Back Office web handlers: the conversation listing shows
// event-only working chats inside the Back Office workspace and hides them
// elsewhere and while the workspace is hidden, the visibility setting reads
// and saves, and the system-owned workspace refuses user edits.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/workspaces"
)

// backOfficeServer builds a server over a fresh database with the stores the
// Back Office handlers need. The conversation_seen table is created here,
// like the running web server creates it, because the listing joins it.
func backOfficeServer(t *testing.T) (*Server, context.Context) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/web.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS conversation_seen (
		conversation_id TEXT PRIMARY KEY,
		turn_id INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{d: Deps{DB: db, Workspaces: workspaces.New(db), Redactor: func() *redact.Redactor { return red }}}, ctx
}

// systemWorkspaceID returns the id of the seeded Back Office workspace.
func systemWorkspaceID(t *testing.T, s *Server) string {
	t.Helper()
	var id string
	if err := s.d.DB.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// eventChat creates a conversation holding one event message in the given
// workspace ("" for none).
func eventChat(t *testing.T, s *Server, ctx context.Context, workspaceID string) string {
	t.Helper()
	id, err := inbox.CreateConversation(ctx, s.d.DB)
	if err != nil {
		t.Fatal(err)
	}
	if workspaceID != "" {
		if _, err := s.d.DB.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inbox.SendEvent(ctx, s.d.DB, id, "[Channel] something happened"); err != nil {
		t.Fatal(err)
	}
	return id
}

// listConversationIDs runs the listing handler and returns the listed ids.
func listConversationIDs(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	rec := httptest.NewRecorder()
	s.listConversations(rec, httptest.NewRequest("GET", "/api/conversations", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, c := range out.Conversations {
		ids[c.ID] = true
	}
	return ids
}

// TestBackOfficeHasSeparateSidebarLimit keeps ordinary chats reachable even
// when recent working chats fill their own section.
func TestBackOfficeHasSeparateSidebarLimit(t *testing.T) {
	s, ctx := backOfficeServer(t)
	ordinary, err := inbox.CreateConversation(ctx, s.d.DB)
	if err != nil {
		t.Fatal(err)
	}
	bo := systemWorkspaceID(t, s)
	for range maxConversations + 1 {
		eventChat(t, s, ctx, bo)
	}
	ids := listConversationIDs(t, s)
	if !ids[ordinary] || len(ids) != maxConversations+1 {
		t.Fatalf("ordinary chat present: %v; total chats: %d", ids[ordinary], len(ids))
	}
}

// TestBackOfficeReplyRollback verifies a rejected send leaves both the
// workspace assignment and the pending inbox unchanged.
func TestBackOfficeReplyRollback(t *testing.T) {
	s, ctx := backOfficeServer(t)
	bo := systemWorkspaceID(t, s)
	id := eventChat(t, s, ctx, bo)
	if _, err := s.queueReply(ctx, id, "A reply with a missing file", []string{"missing"}); err == nil {
		t.Fatal("send with a missing file succeeded")
	}
	var workspace string
	if err := s.d.DB.QueryRow(`SELECT workspace_id FROM conversations WHERE id = ?`, id).Scan(&workspace); err != nil || workspace != bo {
		t.Fatalf("workspace changed after failure: %q, %v", workspace, err)
	}
	var replies int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM inbox_messages WHERE conversation_id = ? AND event = 0`, id).Scan(&replies); err != nil || replies != 0 {
		t.Fatalf("reply escaped rollback: %d, %v", replies, err)
	}
	if _, err := s.queueReply(ctx, id, "A valid reply", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.d.DB.QueryRow(`SELECT COALESCE(workspace_id, '') FROM conversations WHERE id = ?`, id).Scan(&workspace); err != nil || workspace != "" {
		t.Fatalf("valid reply did not promote chat: %q, %v", workspace, err)
	}
}

// TestListConversationsBackOffice checks the listing rules for event-only
// working chats: shown in the Back Office workspace, hidden elsewhere, and
// hidden while the workspace is hidden.
func TestListConversationsBackOffice(t *testing.T) {
	s, ctx := backOfficeServer(t)
	boID := systemWorkspaceID(t, s)
	inBO := eventChat(t, s, ctx, boID)
	loose := eventChat(t, s, ctx, "")
	if _, err := s.d.DB.Exec(`INSERT INTO conversation_turns (conversation_id, kind, content, created_at)
		VALUES (?, 'assistant', ?, CURRENT_TIMESTAMP)`, loose, "\t NO_REPLY \u2003\n"); err != nil {
		t.Fatal(err)
	}
	userWS, err := s.d.Workspaces.Create(ctx, "Mine", "")
	if err != nil {
		t.Fatal(err)
	}
	inUser := eventChat(t, s, ctx, userWS.ID)

	ids := listConversationIDs(t, s)
	if !ids[inBO] {
		t.Error("Back Office working chat is not listed")
	}
	if ids[loose] || ids[inUser] {
		t.Error("event-only chat outside the Back Office is listed")
	}

	if err := s.d.Workspaces.SetHidden(ctx, boID, true); err != nil {
		t.Fatal(err)
	}
	if ids := listConversationIDs(t, s); ids[inBO] {
		t.Error("chat of a hidden workspace is listed")
	}
	if _, err := s.d.DB.ExecContext(ctx, `UPDATE conversations SET title = ? WHERE id = ?`, "Reviewed reminder", inBO); err != nil {
		t.Fatal(err)
	}
	if title, err := s.chatTitle(ctx, inBO); err != nil || title != "Reviewed reminder" {
		t.Fatalf("hidden chat's direct title = %q, %v", title, err)
	}
}

// TestBackOfficeVisibilitySetting checks the setting reads and saves, and
// answers 404 when the database has no system workspace.
func TestBackOfficeVisibilitySetting(t *testing.T) {
	s, ctx := backOfficeServer(t)
	boID := systemWorkspaceID(t, s)

	rec := httptest.NewRecorder()
	s.getBackOffice(rec, httptest.NewRequest("GET", "/api/settings/back-office", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"show":true`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	put := httptest.NewRequest("PUT", "/api/settings/back-office", strings.NewReader(`{"show":false}`))
	put.Header.Set("Content-Type", "application/json")
	s.putBackOffice(rec, put)
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	if bo, err := s.d.Workspaces.Get(ctx, boID); err != nil || !bo.Hidden {
		t.Fatalf("hidden flag: %+v %v", bo, err)
	}
	rec = httptest.NewRecorder()
	s.getBackOffice(rec, httptest.NewRequest("GET", "/api/settings/back-office", nil))
	if !strings.Contains(rec.Body.String(), `"show":false`) {
		t.Fatalf("get after put: %s", rec.Body.String())
	}

	// Without a system workspace the setting has nothing to describe.
	if _, err := s.d.DB.Exec(`DELETE FROM workspaces WHERE system = 1`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.getBackOffice(rec, httptest.NewRequest("GET", "/api/settings/back-office", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get without system workspace: %d", rec.Code)
	}
}

// TestSystemWorkspaceGuards checks the workspace handlers refuse to rename,
// edit or delete the system-owned workspace and say so in the list.
func TestSystemWorkspaceGuards(t *testing.T) {
	s, ctx := backOfficeServer(t)
	boID := systemWorkspaceID(t, s)

	rec := httptest.NewRecorder()
	rename := httptest.NewRequest("PUT", "/api/workspaces/"+boID, strings.NewReader(`{"name":"Renamed"}`))
	rename.Header.Set("Content-Type", "application/json")
	rename.SetPathValue("id", boID)
	s.updateWorkspace(rec, rename)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	del := httptest.NewRequest("DELETE", "/api/workspaces/"+boID, nil)
	del.SetPathValue("id", boID)
	s.deleteWorkspace(rec, del)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	// The workspace is unchanged and flagged in the list.
	bo, err := s.d.Workspaces.Get(ctx, boID)
	if err != nil || bo.Name == "Renamed" || !bo.System {
		t.Fatalf("workspace after refused edits: %+v %v", bo, err)
	}
	rec = httptest.NewRecorder()
	s.listWorkspaces(rec, httptest.NewRequest("GET", "/api/workspaces", nil))
	if !strings.Contains(rec.Body.String(), `"system":true`) {
		t.Fatalf("list does not flag the system workspace: %s", rec.Body.String())
	}
}
