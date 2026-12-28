// Tests for the Mailbox web handlers: the box filter on the message listing,
// archive and unarchive, moving a message to the Trash with its Back Office
// chat cascade (an unpublished system-workspace chat is deleted in the same
// transaction, a promoted or replied-to chat is only unlinked, a busy chat
// answers 409 and trashes nothing, sent mail never cascades), restore, and
// hard delete from the Trash only.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"falco/internal/channel"
	"falco/internal/inbox"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/workspaces"
)

// mailboxServer builds a server over a fresh database with the stores the
// Mailbox handlers need.
func mailboxServer(t *testing.T) (*Server, context.Context) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	records := channel.NewStore(db)
	return &Server{d: Deps{
		DB: db, Channel: channel.New(nil, nil, nil, records, channel.Options{}),
		Workspaces: workspaces.New(db),
		Redactor:   func() *redact.Redactor { return red },
	}}, ctx
}

// mailboxMessage stores one message and returns its id.
func mailboxMessage(t *testing.T, s *Server, ctx context.Context, direction, status, conversationID string) int64 {
	t.Helper()
	id, err := s.d.Channel.Records().CreateMessage(ctx, channel.Message{
		PluginID: "p", InstanceID: "i", Direction: direction, Status: status,
		Subject: "subject", Body: "body", IdempotencyKey: channel.NewKey(), ConversationID: conversationID,
		Recipients: []channel.Recipient{{Identifier: "eve@example.com", IdentifierType: "email", Role: "from"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// mailboxChat opens a conversation, optionally in the given workspace, with
// an optional visible assistant reply (which publishes it).
func mailboxChat(t *testing.T, s *Server, ctx context.Context, workspaceID string, assistantReply bool) string {
	t.Helper()
	id, err := inbox.CreateConversation(ctx, s.d.DB)
	if err != nil {
		t.Fatal(err)
	}
	if workspaceID != "" {
		if _, err := s.d.DB.ExecContext(ctx, `UPDATE conversations SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			t.Fatal(err)
		}
	}
	if assistantReply {
		if _, err := s.d.DB.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
			VALUES (?, 'assistant', '', 'A visible reply', 'now')`, id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// systemWorkspace returns the id of the seeded Back Office workspace.
func systemWorkspace(t *testing.T, s *Server) string {
	t.Helper()
	var id string
	if err := s.d.DB.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// runMailboxAction calls one Mailbox handler with the message id in the path.
func runMailboxAction(t *testing.T, s *Server, handler http.HandlerFunc, method string, id int64) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/channel-messages/"+strconv.FormatInt(id, 10), nil)
	r.SetPathValue("id", strconv.FormatInt(id, 10))
	rec := httptest.NewRecorder()
	handler(rec, r)
	return rec
}

// messageRow reads back a message's filing state.
func messageRow(t *testing.T, s *Server, id int64) (archived, deleted, conversation string) {
	t.Helper()
	if err := s.d.DB.QueryRow(`SELECT COALESCE(archived_at, ''), COALESCE(deleted_at, ''), conversation_id
		FROM channel_messages WHERE id = ?`, id).Scan(&archived, &deleted, &conversation); err != nil {
		t.Fatal(err)
	}
	return archived, deleted, conversation
}

// TestMailboxBoxParam checks the listing handler maps the box parameter to
// the server-side filters and refuses an unknown box.
func TestMailboxBoxParam(t *testing.T) {
	s, ctx := mailboxServer(t)
	in := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	out := mailboxMessage(t, s, ctx, "out", channel.MsgSent, "")
	listed := func(query string) (int, []int64) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.getChannelMessages(rec, httptest.NewRequest("GET", "/api/channel-messages?"+query, nil))
		var out struct {
			Messages []struct {
				ID int64 `json:"id"`
			} `json:"messages"`
		}
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		ids := []int64{}
		for _, m := range out.Messages {
			ids = append(ids, m.ID)
		}
		return rec.Code, ids
	}
	if code, ids := listed("box=inbox"); code != http.StatusOK || len(ids) != 1 || ids[0] != in {
		t.Errorf("box=inbox: code %d ids %v", code, ids)
	}
	if code, ids := listed("box=sent"); code != http.StatusOK || len(ids) != 1 || ids[0] != out {
		t.Errorf("box=sent: code %d ids %v", code, ids)
	}
	if code, ids := listed("box=archive"); code != http.StatusOK || len(ids) != 0 {
		t.Errorf("box=archive: code %d ids %v", code, ids)
	}
	if code, _ := listed("box=bogus"); code != http.StatusBadRequest {
		t.Errorf("box=bogus: code %d, want 400", code)
	}
	// The plain listing the Review page uses still sees everything.
	if code, ids := listed(""); code != http.StatusOK || len(ids) != 2 {
		t.Errorf("plain listing: code %d ids %v", code, ids)
	}
}

// TestMailboxPage keeps filters ahead of the page limit and leaves the oldest
// message reachable after newer messages arrive.
func TestMailboxPage(t *testing.T) {
	s, ctx := mailboxServer(t)
	old := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	newest := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	mailboxMessage(t, s, ctx, "out", channel.MsgSent, "")
	get := func(url string) (int, []channel.Message, int64) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.getChannelMessages(rec, httptest.NewRequest("GET", "/api/channel-messages?box=inbox&limit=1"+url, nil))
		var page struct {
			Messages []channel.Message `json:"messages"`
			Next     int64             `json:"next_before_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return rec.Code, page.Messages, page.Next
	}
	code, page, next := get("")
	if code != http.StatusOK || len(page) != 1 || page[0].ID != newest || next != newest {
		t.Fatalf("first page: %d %+v %d", code, page, next)
	}
	mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	code, page, next = get("&before_id=" + strconv.FormatInt(next, 10))
	if code != http.StatusOK || len(page) != 1 || page[0].ID != old || next != 0 {
		t.Fatalf("last page: %d %+v %d", code, page, next)
	}
	if code, _, _ := get("&before_id=0"); code != http.StatusBadRequest {
		t.Fatalf("invalid cursor returned %d", code)
	}
}

// TestArchiveMessageHandlers checks archive and unarchive answer with the
// message, refuse a repeated action with 409, and refuse a trashed message.
func TestArchiveMessageHandlers(t *testing.T) {
	s, ctx := mailboxServer(t)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	if rec := runMailboxAction(t, s, s.archiveMessage, "POST", id); rec.Code != http.StatusOK {
		t.Fatalf("archive: %d %s", rec.Code, rec.Body)
	}
	if archived, _, _ := messageRow(t, s, id); archived == "" {
		t.Error("archive did not set archived_at")
	}
	if rec := runMailboxAction(t, s, s.archiveMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Errorf("second archive: %d, want 409", rec.Code)
	}
	if rec := runMailboxAction(t, s, s.unarchiveMessage, "POST", id); rec.Code != http.StatusOK {
		t.Fatalf("unarchive: %d %s", rec.Code, rec.Body)
	}
	if archived, _, _ := messageRow(t, s, id); archived != "" {
		t.Error("unarchive did not clear archived_at")
	}
	if rec := runMailboxAction(t, s, s.unarchiveMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Errorf("second unarchive: %d, want 409", rec.Code)
	}
	if rec := runMailboxAction(t, s, s.archiveMessage, "POST", 9999); rec.Code != http.StatusNotFound {
		t.Errorf("archive of an unknown message: %d, want 404", rec.Code)
	}
	// A trashed message cannot be archived.
	if err := s.d.Channel.Records().TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.archiveMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Errorf("archive of a trashed message: %d, want 409", rec.Code)
	}
}

// TestTrashCascadesBackOfficeChat checks that trashing inbound mail linked to
// an unpublished Back Office chat deletes the chat atomically and
// trashes the message, unlinked.
func TestTrashCascadesBackOfficeChat(t *testing.T) {
	s, ctx := mailboxServer(t)
	chat := mailboxChat(t, s, ctx, systemWorkspace(t, s), false)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, chat)
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusOK {
		t.Fatalf("trash: %d %s", rec.Code, rec.Body)
	}
	var chats int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, chat).Scan(&chats); err != nil || chats != 0 {
		t.Errorf("cascaded chat still exists: %d (%v)", chats, err)
	}
	if _, deleted, conv := messageRow(t, s, id); deleted == "" || conv != "" {
		t.Errorf("trashed message: deleted_at %q, conversation %q", deleted, conv)
	}
	// Trashing again answers 409 and deletes nothing more.
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Errorf("second trash: %d, want 409", rec.Code)
	}
}

// TestTrashKeepsOtherChats checks that a promoted chat, a Back Office chat
// with a visible reply and any other linked chat are kept and only unlinked,
// and that sent mail never cascades.
func TestTrashKeepsOtherChats(t *testing.T) {
	s, ctx := mailboxServer(t)
	bo := systemWorkspace(t, s)
	mine, err := s.d.Workspaces.Create(ctx, "Mine", "")
	if err != nil {
		t.Fatal(err)
	}
	promoted := mailboxChat(t, s, ctx, "", false)   // promoted out of the Back Office
	replied := mailboxChat(t, s, ctx, bo, true)     // Back Office chat with a visible reply
	other := mailboxChat(t, s, ctx, mine.ID, false) // a chat in a user's own workspace
	for name, chat := range map[string]string{"promoted": promoted, "replied": replied, "other": other} {
		id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, chat)
		if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusOK {
			t.Fatalf("trash (%s): %d %s", name, rec.Code, rec.Body)
		}
		var chats int
		if err := s.d.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, chat).Scan(&chats); err != nil || chats != 1 {
			t.Errorf("%s chat was deleted: %d (%v)", name, chats, err)
		}
		if _, deleted, conv := messageRow(t, s, id); deleted == "" || conv != "" {
			t.Errorf("%s message: deleted_at %q, conversation %q", name, deleted, conv)
		}
	}
	// Sent mail keeps its origin chat and never cascades.
	origin := mailboxChat(t, s, ctx, bo, false)
	out := mailboxMessage(t, s, ctx, "out", channel.MsgSent, origin)
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", out); rec.Code != http.StatusOK {
		t.Fatalf("trash sent mail: %d %s", rec.Code, rec.Body)
	}
	var chats int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, origin).Scan(&chats); err != nil || chats != 1 {
		t.Errorf("sent mail cascaded: %d (%v)", chats, err)
	}
	if _, deleted, conv := messageRow(t, s, out); deleted == "" || conv != origin {
		t.Errorf("trashed sent mail: deleted_at %q, conversation %q", deleted, conv)
	}
}

// TestTrashBusyChat checks that a busy linked chat answers 409 and nothing is
// trashed.
func TestTrashBusyChat(t *testing.T) {
	s, ctx := mailboxServer(t)
	chat := mailboxChat(t, s, ctx, systemWorkspace(t, s), false)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, chat)
	if _, err := s.d.DB.Exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', 'running', 'test')`, chat); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Fatalf("trash with a busy chat: %d, want 409", rec.Code)
	}
	if _, deleted, conv := messageRow(t, s, id); deleted != "" || conv != chat {
		t.Errorf("busy chat trash changed the message: deleted_at %q, conversation %q", deleted, conv)
	}
	var chats int
	if err := s.d.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, chat).Scan(&chats); err != nil || chats != 1 {
		t.Errorf("busy chat was deleted: %d (%v)", chats, err)
	}
	if _, err := s.d.DB.Exec(`UPDATE conversation_runs SET state = 'idle', owner = '' WHERE conversation_id = ?`, chat); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusOK {
		t.Errorf("trash after the run completed: %d %s", rec.Code, rec.Body)
	}
}

// TestTrashCascadeRollback verifies a failed cascade does not change the message.
func TestTrashCascadeRollback(t *testing.T) {
	s, ctx := mailboxServer(t)
	chat := mailboxChat(t, s, ctx, systemWorkspace(t, s), false)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, chat)
	if _, err := s.d.DB.Exec(`CREATE TRIGGER reject_test_delete BEFORE DELETE ON conversations
		BEGIN SELECT RAISE(ABORT, 'fixture blocks deletion'); END`); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.trashMessage, "POST", id); rec.Code != http.StatusInternalServerError {
		t.Fatalf("trash: %d %s", rec.Code, rec.Body)
	}
	if _, deleted, conv := messageRow(t, s, id); deleted != "" || conv != chat {
		t.Fatalf("failed cascade changed the message: deleted_at %q, conversation %q", deleted, conv)
	}
}

// TestRestoreMessageHandler checks restore returns a trashed message to its
// box, refuses a message that is not in the Trash, and does not recreate the
// chat link.
func TestRestoreMessageHandler(t *testing.T) {
	s, ctx := mailboxServer(t)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	if rec := runMailboxAction(t, s, s.restoreMessage, "POST", id); rec.Code != http.StatusConflict {
		t.Errorf("restore of a message not in the Trash: %d, want 409", rec.Code)
	}
	if err := s.d.Channel.Records().TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.restoreMessage, "POST", id); rec.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	if _, deleted, _ := messageRow(t, s, id); deleted != "" {
		t.Error("restore did not clear deleted_at")
	}
	if rec := runMailboxAction(t, s, s.restoreMessage, "POST", 9999); rec.Code != http.StatusNotFound {
		t.Errorf("restore of an unknown message: %d, want 404", rec.Code)
	}
}

// TestHardDeleteMessageHandler checks that only a trashed message can be
// deleted forever: anything else answers 409, an unknown id 404, and a
// trashed message goes for good with 204.
func TestHardDeleteMessageHandler(t *testing.T) {
	s, ctx := mailboxServer(t)
	id := mailboxMessage(t, s, ctx, "in", channel.MsgReceived, "")
	if rec := runMailboxAction(t, s, s.hardDeleteMessage, "DELETE", id); rec.Code != http.StatusConflict {
		t.Errorf("hard delete outside the Trash: %d, want 409", rec.Code)
	}
	if rec := runMailboxAction(t, s, s.hardDeleteMessage, "DELETE", 9999); rec.Code != http.StatusNotFound {
		t.Errorf("hard delete of an unknown message: %d, want 404", rec.Code)
	}
	if err := s.d.Channel.Records().TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if rec := runMailboxAction(t, s, s.hardDeleteMessage, "DELETE", id); rec.Code != http.StatusNoContent {
		t.Fatalf("hard delete from the Trash: %d %s", rec.Code, rec.Body)
	}
	if _, err := s.d.Channel.Records().GetMessage(ctx, id); !errors.Is(err, channel.ErrNotFound) {
		t.Errorf("hard-deleted message still loads: %v", err)
	}
}
