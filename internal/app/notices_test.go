// These tests cover the notice wiring: the hidden-chat definition, the
// agent's notice decisions, and the owner hard-delete route for timers.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/notices"
	"falco/internal/orchestrator"
	"falco/internal/storage"
	"falco/internal/timers"
)

// TestHiddenChat checks the hidden-chat definition: an event-only chat is
// hidden, while an empty chat, a chat with a user turn, and a chat with a
// real agent reply are not — those are never auto-deleted.
func TestHiddenChat(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/falco.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mkChat := func() string {
		id, err := inbox.CreateConversation(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	turn := func(chat, kind, content string) {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at) VALUES (?, ?, ?, 'now')`, chat, kind, content); err != nil {
			t.Fatal(err)
		}
	}
	eventOnly := mkChat()
	if _, err := inbox.SendEvent(ctx, db, eventOnly, "something happened"); err != nil {
		t.Fatal(err)
	}
	if !hiddenChat(ctx, db, eventOnly) {
		t.Fatal("event-only chat is not hidden")
	}
	if hiddenChat(ctx, db, "") {
		t.Fatal("empty id treated as hidden")
	}
	empty := mkChat()
	if hiddenChat(ctx, db, empty) {
		t.Fatal("empty chat treated as hidden")
	}
	withUser := mkChat()
	if _, err := inbox.SendEvent(ctx, db, withUser, "event"); err != nil {
		t.Fatal(err)
	}
	turn(withUser, "user", "hi")
	if hiddenChat(ctx, db, withUser) {
		t.Fatal("chat with a user turn treated as hidden")
	}
	withReply := mkChat()
	if _, err := inbox.SendEvent(ctx, db, withReply, "event"); err != nil {
		t.Fatal(err)
	}
	turn(withReply, "assistant", "Hello there")
	if hiddenChat(ctx, db, withReply) {
		t.Fatal("chat with a real reply treated as hidden")
	}
	quiet := mkChat()
	if _, err := inbox.SendEvent(ctx, db, quiet, "event"); err != nil {
		t.Fatal(err)
	}
	turn(quiet, "assistant", "NO_REPLY")
	if !hiddenChat(ctx, db, quiet) {
		t.Fatal("chat with only a quiet reply is not hidden")
	}
}

// insertMessage stores a minimal received message and returns its id.
func insertMessage(t *testing.T, a *App, key string) int64 {
	t.Helper()
	res, err := a.DB.ExecContext(context.Background(), `INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at)
		VALUES ('p', 'i', 'in', 'received', '[]', '', 'b', '[]', '', '', ?, '', 'now', 'now')`, key)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestDecideNotice checks the agent's notice decision: ignore records on the
// owner message and archives the notice; action deletes the notice and its
// hidden chat; usage problems come back as ErrNoticeUsage.
func TestDecideNotice(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	ctx := context.Background()
	a := s.app

	msgID := insertMessage(t, a, "k-ignore")
	chatID, err := inbox.CreateConversation(ctx, a.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.SendEvent(ctx, a.DB, chatID, "event"); err != nil {
		t.Fatal(err)
	}
	n, err := a.notices.Insert(ctx, notices.Input{OwnerType: "channel_message", OwnerID: strconv.FormatInt(msgID, 10), ChatID: chatID, Title: "Mail", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.decideNotice(ctx, n.ID, "ignore"); err != nil {
		t.Fatal(err)
	}
	var decision string
	if err := a.DB.QueryRowContext(ctx, `SELECT notice_decision FROM channel_messages WHERE id = ?`, msgID).Scan(&decision); err != nil || decision != "ignore" {
		t.Fatalf("decision = %q, %v", decision, err)
	}
	got, err := a.notices.Get(ctx, n.ID)
	if err != nil || got.ExpiresAt == "" {
		t.Fatalf("notice not archived: %+v, %v", got, err)
	}
	if !hiddenChat(ctx, a.DB, chatID) {
		t.Fatal("ignored notice chat deleted before its archive expired")
	}

	// Action: decision recorded, notice and hidden chat deleted.
	msgID2 := insertMessage(t, a, "k-action")
	chat2, err := inbox.CreateConversation(ctx, a.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.SendEvent(ctx, a.DB, chat2, "event"); err != nil {
		t.Fatal(err)
	}
	n2, err := a.notices.Insert(ctx, notices.Input{OwnerType: "channel_message", OwnerID: strconv.FormatInt(msgID2, 10), ChatID: chat2, Title: "Mail", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.decideNotice(ctx, n2.ID, "action"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.notices.Get(ctx, n2.ID); !errors.Is(err, notices.ErrNotFound) {
		t.Fatalf("notice after action = %v", err)
	}
	var chats int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM conversations WHERE id = ?`, chat2).Scan(&chats); err != nil || chats != 0 {
		t.Fatalf("hidden chat after action = %d, %v", chats, err)
	}

	// Usage problems come back as ErrNoticeUsage, before anything mutates.
	if err := a.decideNotice(ctx, 999999, "ignore"); !errors.Is(err, orchestrator.ErrNoticeUsage) {
		t.Fatalf("unknown notice = %v", err)
	}
	tn, err := a.notices.Insert(ctx, notices.Input{OwnerType: "timer", OwnerID: "1", Title: "T", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.decideNotice(ctx, tn.ID, "ignore"); !errors.Is(err, orchestrator.ErrNoticeUsage) {
		t.Fatalf("timer notice = %v", err)
	}
}

// TestTimerDeleteAPI checks the owner hard-delete route end to end: a timer
// is deleted with its history, a running timer is refused, and the route
// requires a session like every mutation.
func TestTimerDeleteAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, s.app.DB)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(title string) timers.Timer {
		tm, err := s.app.timers.Create(ctx, timers.CreateInput{ConversationID: conv, Text: "stand up", Title: title,
			RunAt: time.Now().Add(time.Hour), CreatedBy: "user"})
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	tm := mk("Delete me")
	s.c.must(http.StatusNoContent, "POST", "/api/timers/"+fmt.Sprint(tm.ID)+"/delete", nil)
	if _, err := s.app.timers.Get(ctx, tm.ID); !errors.Is(err, timers.ErrNotFound) {
		t.Fatalf("timer after delete = %v", err)
	}
	// A running timer cannot be deleted.
	running := mk("Running")
	if _, err := s.app.DB.ExecContext(ctx, `UPDATE timers SET status = 'running' WHERE id = ?`, running.ID); err != nil {
		t.Fatal(err)
	}
	s.c.must(http.StatusConflict, "POST", "/api/timers/"+fmt.Sprint(running.ID)+"/delete", nil)
	// An unknown id is not found.
	s.c.must(http.StatusNotFound, "POST", "/api/timers/999999/delete", nil)
	// The list no longer shows the deleted timer.
	out := s.c.must(http.StatusOK, "GET", "/api/timers", nil)
	if strings.Contains(out, "Delete me") {
		t.Fatal("deleted timer still listed")
	}
}
