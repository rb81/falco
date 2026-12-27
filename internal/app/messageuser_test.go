// Tests for the message_user tool's handler in the running app: it opens a
// fresh chat in the global list holding the agent's message, records the Back
// Office working chat as the origin as data, and the origin reference keeps
// the working chat alive in the prune sweeper while the user chat exists.
package app

import (
	"context"
	"net/http"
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
	// The message is stored as an assistant turn, so the user sees it at once.
	var kind, content string
	if err := s.app.DB.QueryRow(`SELECT kind, content FROM conversation_turns WHERE conversation_id = ?`, id).Scan(&kind, &content); err != nil {
		t.Fatal(err)
	}
	if kind != "assistant" || content != "The report is ready.\nSecond line." {
		t.Fatalf("turn: kind %q content %q", kind, content)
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
		Messages []struct {
			Kind    string `json:"kind"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	decode(t, s.c.must(http.StatusOK, "GET", "/api/conversations/"+id+"/messages?after=0", nil), &list)
	if len(list.Messages) != 1 || list.Messages[0].Kind != "assistant" || list.Messages[0].Content != "Hello user." {
		t.Fatalf("history: %+v", list.Messages)
	}
	_ = ctx
}
