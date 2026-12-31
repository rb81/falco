// Tests for the message_user tool's handler in the running app: it opens a
// fresh chat in the global list holding the agent's message, records the Back
// Office working chat as the origin as data, and the origin reference keeps
// the working chat alive in the prune sweeper while the user chat exists.
package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestMessageUserChat checks the handler opens a global chat with the message
// as an assistant turn, the origin recorded as data, and the chat listed.
func TestMessageUserChat(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)
	working := newEventChat(t, s, boID, "[Timer] Stand up.")

	id, err := s.app.messageUserChat(ctx, working, "The report is ready.\nSecond line.")
	if err != nil {
		t.Fatalf("messageUserChat: %v", err)
	}
	// The chat is global (no workspace), titled from the message's first line,
	// and records the working chat as its origin.
	var workspace, origin, title string
	if err := s.app.DB.QueryRow(`SELECT COALESCE(workspace_id, ''), COALESCE(origin_chat_id, ''), title FROM conversations WHERE id = ?`, id).
		Scan(&workspace, &origin, &title); err != nil {
		t.Fatal(err)
	}
	if workspace != "" || origin != working || title != "The report is ready." {
		t.Fatalf("chat: workspace %q origin %q title %q", workspace, origin, title)
	}
	// The delivery marks the working chat as delivered to the user.
	var delivered int
	if err := s.app.DB.QueryRow(`SELECT user_delivered FROM conversations WHERE id = ?`, working).Scan(&delivered); err != nil || delivered != 1 {
		t.Fatalf("working chat user_delivered = %d, err = %v; want 1", delivered, err)
	}
	// The message is stored as an assistant turn, so the user sees it at once.
	var kind, content string
	if err := s.app.DB.QueryRow(`SELECT kind, content FROM conversation_turns WHERE conversation_id = ?`, id).Scan(&kind, &content); err != nil {
		t.Fatal(err)
	}
	if kind != "assistant" || content != "The report is ready.\nSecond line." {
		t.Fatalf("turn: kind %q content %q", kind, content)
	}
	// The delivery rings the bell: a reply notification links to the new chat.
	var nkind, ntitle, nbody, nlink, nconv string
	if err := s.app.DB.QueryRow(`SELECT kind, title, body, link, conversation_id FROM notifications WHERE conversation_id = ?`, id).
		Scan(&nkind, &ntitle, &nbody, &nlink, &nconv); err != nil {
		t.Fatalf("notification: %v", err)
	}
	if nkind != "reply" || ntitle != "Falco has replied" || nbody != "The report is ready." ||
		nlink != "#/chat/"+id || nconv != id {
		t.Fatalf("notification: kind %q title %q body %q link %q chat %q", nkind, ntitle, nbody, nlink, nconv)
	}
	// The chat is listed in the global chat list.
	if !listedChats(t, s.c)[id] {
		t.Fatal("opened chat is not listed")
	}
}

// TestMessageUserOriginKeepsWorkingChat checks the prune sweeper keeps a Back
// Office working chat while a user chat names it as origin, and prunes it once
// that user chat is gone (the reference is cleared on delete).
func TestMessageUserOriginKeepsWorkingChat(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)
	working := newEventChat(t, s, boID, "[Timer] Stand up.")
	alone := newEventChat(t, s, boID, "[Timer] Nothing connected.")
	if _, err := s.app.DB.Exec(`UPDATE inbox_messages SET delivered = 1 WHERE conversation_id IN (?, ?)`, working, alone); err != nil {
		t.Fatal(err)
	}
	user, err := s.app.messageUserChat(ctx, working, "Hello user.")
	if err != nil {
		t.Fatal(err)
	}
	// Everything is older than the cutoff, so only connections keep chats.
	cutoff := time.Now().UTC().Add(time.Hour)
	deleted, err := s.app.pruneBackOffice(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("pruned %d chats, want 1 (the unconnected one)", deleted)
	}
	for id, want := range map[string]bool{working: true, alone: false, user: true} {
		var n int
		if err := s.app.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != want {
			t.Fatalf("chat %s present = %v, want %v", id, n == 1, want)
		}
	}
	// Deleting the user chat removes the origin reference with it, so the
	// working chat is connected to nothing and is pruned on the next sweep.
	if err := s.app.Loop.Delete(ctx, user); err != nil {
		t.Fatalf("delete user chat: %v", err)
	}
	if _, err := s.app.pruneBackOffice(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.app.DB.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, working).Scan(&n); err != nil || n != 0 {
		t.Fatalf("working chat after prune: %d, %v", n, err)
	}
}

// TestMessageUserChatListed checks the opened chat answers the conversation
// API like any user chat (history shows the message).
func TestMessageUserChatHistory(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	working := newEventChat(t, s, backOfficeID(t, s), "[Timer] Stand up.")
	id, err := s.app.messageUserChat(ctx, working, "Hello user.")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Provenance struct {
			Source string `json:"source"`
			Origin string `json:"origin_chat_id"`
		} `json:"provenance"`
		Messages []struct {
			Kind    string `json:"kind"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	decode(t, s.c.must(http.StatusOK, "GET", "/api/conversations/"+id+"/messages?after=0", nil), &list)
	if len(list.Messages) != 1 || list.Messages[0].Kind != "assistant" || list.Messages[0].Content != "Hello user." {
		t.Fatalf("history: %+v", list.Messages)
	}
	if list.Provenance.Source != "back_office" || list.Provenance.Origin != working {
		t.Fatalf("unexpected provenance: %+v", list.Provenance)
	}
	if err := s.app.Loop.Delete(ctx, working); err != nil {
		t.Fatal(err)
	}
	list.Provenance.Origin = ""
	decode(t, s.c.must(http.StatusOK, "GET", "/api/conversations/"+id+"/messages", nil), &list)
	if list.Provenance.Source != "back_office" || list.Provenance.Origin != "" {
		t.Fatalf("provenance after origin was deleted: %+v", list.Provenance)
	}
}

// TestMessageUserTitleFallback checks the chat list names an assistant-only
// chat from its first visible message when its title is cleared: the fallback
// reads the first turn of any message kind, not only a user turn, and never
// the quiet NO_REPLY sentinel.
func TestMessageUserTitleFallback(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)
	working := newEventChat(t, s, boID, "[Timer] Stand up.")
	id, err := s.app.messageUserChat(ctx, working, "The report is ready.\nSecond line.")
	if err != nil {
		t.Fatal(err)
	}
	// Clearing the title restores the automatic name, which for this chat can
	// only come from the agent's own message — there is no user turn.
	s.c.must(http.StatusOK, "PUT", "/api/conversations/"+id, map[string]string{"title": ""})
	titles := func() map[string]string {
		t.Helper()
		var list struct {
			Conversations []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"conversations"`
		}
		decode(t, s.c.must(http.StatusOK, "GET", "/api/conversations", nil), &list)
		out := map[string]string{}
		for _, c := range list.Conversations {
			out[c.ID] = c.Title
		}
		return out
	}
	if got := titles()[id]; got != "The report is ready.\nSecond line." {
		t.Fatalf("assistant-only chat title = %q, want the start of its message", got)
	}

	// A working chat whose only answer is the quiet sentinel does not get
	// "NO_REPLY" as its name either.
	quiet := newEventChat(t, s, boID, "[Timer] Nothing to say.")
	if _, err := s.app.DB.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES (?, 'assistant', '', 'NO_REPLY', 'now')`, quiet); err != nil {
		t.Fatal(err)
	}
	s.c.must(http.StatusOK, "PUT", "/api/conversations/"+quiet, map[string]string{"title": ""})
	if got := titles()[quiet]; got == "NO_REPLY" || strings.Contains(got, "NO_REPLY") {
		t.Fatalf("quiet chat titled from the sentinel: %q", got)
	}
}
