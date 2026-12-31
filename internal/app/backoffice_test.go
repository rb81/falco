// Tests for the Back Office pathway through the running app: a trigger opens
// a fresh chat in the system-owned workspace, an accepted inbound message is
// linked to its chat, the workspace refuses user edits, the listing shows
// Back Office working chats (unless hidden), a user reply promotes the chat
// to the global list, and the prune sweeper deletes only old unpublished
// unconnected Back Office chats.
package app

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/timers"
)

// backOfficeID returns the id of the seeded system-owned workspace.
func backOfficeID(t *testing.T, s *started) string {
	t.Helper()
	return backOfficeIDOf(t, s.app.DB)
}

// backOfficeIDOf returns the system workspace id from any database.
func backOfficeIDOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&id); err != nil {
		t.Fatalf("back office workspace: %v", err)
	}
	return id
}

// newEventChat creates a conversation holding one event message, in the given
// workspace ("" for none), without waking the agent.
func newEventChat(t *testing.T, s *started, workspaceID, text string) string {
	t.Helper()
	return newEventChatDB(t, s.app.DB, workspaceID, text)
}

// newEventChatDB creates a conversation holding one event message in db, in
// the given workspace ("" for none), without waking the agent.
func newEventChatDB(t *testing.T, db *sql.DB, workspaceID, text string) string {
	t.Helper()
	ctx := context.Background()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if workspaceID != "" {
		if _, err := db.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inbox.SendEvent(ctx, db, id, text); err != nil {
		t.Fatal(err)
	}
	return id
}

// newDeliveredEventChat creates a conversation holding one event message that
// is already delivered, in a single transaction. While the app's background
// loops run, an undelivered event is claimable by the waker's sweep, which
// opens a run row and races a second-statement "SET delivered = 1"; creating the
// event delivered from the start removes that window.
func newDeliveredEventChat(t *testing.T, s *started, workspaceID, text string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := s.app.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id, err := inbox.CreateConversationTx(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if workspaceID != "" {
		if _, err := tx.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, workspaceID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO inbox_messages(conversation_id, content, created_at, delivered, event, system)
		VALUES (?, ?, ?, 1, 1, 0)`, id, text, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id
}

// conversationWorkspace returns the workspace id of a chat, "" for none.
func conversationWorkspace(t *testing.T, s *started, id string) string {
	t.Helper()
	var workspace string
	if err := s.app.DB.QueryRow(`SELECT COALESCE(workspace_id, '') FROM conversations WHERE id = ?`, id).Scan(&workspace); err != nil {
		t.Fatalf("read chat workspace: %v", err)
	}
	return workspace
}

// listedChats returns the ids GET /api/conversations lists.
func listedChats(t *testing.T, c *client) map[string]bool {
	t.Helper()
	var list struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/conversations", nil), &list)
	out := map[string]bool{}
	for _, conv := range list.Conversations {
		out[conv.ID] = true
	}
	return out
}

// TestBackOfficeTrigger checks a trigger opens a fresh chat in the Back Office
// workspace with its event, and that an accepted inbound message is linked to
// its chat through channel_messages.conversation_id.
func TestBackOfficeTrigger(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)

	// An accepted inbound message waits in the log, not yet linked to a chat.
	res, err := s.app.DB.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, auth, created_at, updated_at)
		VALUES ('p', 'i', 'in', 'received', '[]', '', 'body', '[]', '', '', 'in-key-1', '', '', '', 0, '', 'now', 'now')`)
	if err != nil {
		t.Fatal(err)
	}
	msgID, _ := res.LastInsertId()

	if err := s.app.notifyInbound(ctx, "Message from eve@example.com", "[Channel] A new message arrived.", msgID); err != nil {
		t.Fatalf("notifyInbound: %v", err)
	}
	// The chat exists in the Back Office workspace with the given title, and
	// the message points at it.
	var chatID, title, workspace string
	if err := s.app.DB.QueryRow(`SELECT id, title, COALESCE(workspace_id, '') FROM conversations WHERE id = (
		SELECT conversation_id FROM channel_messages WHERE id = ?)`, msgID).Scan(&chatID, &title, &workspace); err != nil {
		t.Fatalf("linked chat: %v", err)
	}
	if workspace != boID || title != "Message from eve@example.com" {
		t.Fatalf("linked chat workspace %q title %q", workspace, title)
	}
	var events int
	if err := s.app.DB.QueryRow(`SELECT count(*) FROM inbox_messages WHERE conversation_id = ? AND event = 1 AND content LIKE '%A new message arrived%'`, chatID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("event message: %d %v", events, err)
	}

	// A second trigger (no message) opens its own fresh chat, not a shared one.
	otherID, err := s.app.trigger(ctx, "Timer fired", "[Timer] Stand up.", 0)
	if err != nil {
		t.Fatalf("trigger: %v", err)
	}
	if otherID == chatID {
		t.Fatal("two triggers shared one chat")
	}
	if got := conversationWorkspace(t, s, otherID); got != boID {
		t.Fatalf("trigger chat workspace: %q", got)
	}
}

// TestBackOfficeListing checks the listing rules: an event-only working chat
// shows inside the Back Office workspace, stays hidden anywhere else, and
// disappears when the workspace is hidden.
func TestBackOfficeListing(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	boID := backOfficeID(t, s)

	inBO := newEventChat(t, s, boID, "[Channel] working chat")
	loose := newEventChat(t, s, "", "[Channel] loose event chat")
	var userWS struct {
		ID string `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Mine"}), &userWS)
	inUser := newEventChat(t, s, userWS.ID, "[Channel] user workspace event chat")

	listed := listedChats(t, c)
	if !listed[inBO] {
		t.Fatal("Back Office working chat is not listed")
	}
	if listed[loose] || listed[inUser] {
		t.Fatal("event-only chat outside the Back Office is listed")
	}

	// The hide toggle removes the workspace's chats from the listing but
	// keeps the workspace itself, flagged, in the workspace list.
	c.must(http.StatusOK, "PUT", "/api/settings/back-office", map[string]bool{"show": false})
	var setting struct {
		Show bool `json:"show"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/settings/back-office", nil), &setting)
	if setting.Show {
		t.Fatal("back office setting did not save")
	}
	if listedChats(t, c)[inBO] {
		t.Fatal("hidden Back Office chat is still listed")
	}
	var wsList struct {
		Workspaces []struct {
			ID     string `json:"id"`
			System bool   `json:"system"`
			Hidden bool   `json:"hidden"`
		} `json:"workspaces"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/workspaces", nil), &wsList)
	var found bool
	for _, w := range wsList.Workspaces {
		if w.ID == boID {
			found = true
			if !w.System || !w.Hidden {
				t.Fatalf("back office flags: %+v", w)
			}
		}
	}
	if !found {
		t.Fatal("hidden Back Office workspace missing from the workspace list")
	}

	// Showing it again brings the working chats back.
	c.must(http.StatusOK, "PUT", "/api/settings/back-office", map[string]bool{"show": true})
	if !listedChats(t, c)[inBO] {
		t.Fatal("shown Back Office chat is not listed")
	}
}

// TestBackOfficePromotion checks a user message in a Back Office chat moves
// the chat to the global list, and leaves other chats where they are.
func TestBackOfficePromotion(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	boID := backOfficeID(t, s)

	inBO := newEventChat(t, s, boID, "[Channel] working chat")
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+inBO+"/messages", map[string]string{"content": "tell me more"})
	if got := conversationWorkspace(t, s, inBO); got != "" {
		t.Fatalf("replied chat still in workspace %q", got)
	}

	// A chat in a user's own workspace is not promoted anywhere.
	var userWS struct {
		ID string `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Mine"}), &userWS)
	inUser := newEventChat(t, s, userWS.ID, "[Channel] user workspace event chat")
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+inUser+"/messages", map[string]string{"content": "hello"})
	if got := conversationWorkspace(t, s, inUser); got != userWS.ID {
		t.Fatalf("user workspace chat moved to %q", got)
	}
}

// TestBackOfficeContinue keeps the workspace, adds an event, and rejects duplicate
// and unsafe continuation requests.
func TestBackOfficeContinue(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	boID := backOfficeID(t, s)
	id := newDeliveredEventChat(t, s, boID, "[Timer] working chat")
	db := s.app.DB
	if _, err := db.Exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner)
		VALUES (?, 'idle', 'limit_reached', '')`, id); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + id + "/continue"
	c.must(http.StatusAccepted, "POST", path, nil)
	if got := conversationWorkspace(t, s, id); got != boID {
		t.Fatalf("Continue moved chat to %q, want Back Office", got)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM inbox_messages WHERE conversation_id = ? AND event = 1 AND content LIKE 'The user chose to continue%'`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("continuation events = %d, err = %v", count, err)
	}
	c.must(http.StatusConflict, "POST", path, nil)
	if _, err := db.Exec(`UPDATE conversation_runs SET state = 'uncertain' WHERE conversation_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusConflict, "POST", path, nil)
}

// TestBackOfficeWorkspaceProtected checks the system-owned workspace refuses
// renames, edits, deletion and chats moved into it by hand, while still being
// readable.
func TestBackOfficeWorkspaceProtected(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	boID := backOfficeID(t, s)

	// It reads normally, with its notice text and the system flag.
	var bo struct {
		ID           string  `json:"id"`
		Name         string  `json:"name"`
		Instructions *string `json:"instructions"`
		System       bool    `json:"system"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/workspaces/"+boID, nil), &bo)
	if !bo.System || bo.Instructions == nil || !strings.Contains(*bo.Instructions, "owned by Falco") {
		t.Fatalf("back office read: %+v", bo)
	}

	// Renaming, editing and deleting are refused.
	c.must(http.StatusForbidden, "PUT", "/api/workspaces/"+boID, map[string]string{"name": "Renamed"})
	c.must(http.StatusForbidden, "PUT", "/api/workspaces/"+boID, map[string]string{"instructions": "edited"})
	c.must(http.StatusForbidden, "DELETE", "/api/workspaces/"+boID, nil)

	// Chats cannot be moved into it by hand, one or many, nor started in it.
	plain := newEventChat(t, s, "", "[Channel] loose event chat")
	c.must(http.StatusForbidden, "PUT", "/api/conversations/"+plain+"/workspace", map[string]any{"workspace_id": boID})
	c.must(http.StatusForbidden, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{plain}, "workspace_id": boID})
	c.must(http.StatusForbidden, "POST", "/api/conversations", map[string]string{"workspace_id": boID})
	var n int
	if err := s.app.DB.QueryRow(`SELECT count(*) FROM conversations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("refused creates left strays: %d %v", n, err)
	}
	if got := conversationWorkspace(t, s, plain); got != "" {
		t.Fatalf("refused move changed the chat: %q", got)
	}

	// Nor out of it: a Back Office chat refuses every hand move — to no
	// workspace, to a user workspace, in a batch — because a move out would
	// strand it (the global list hides event-only chats and the sweeper only
	// scans the Back Office). Replying in the chat is the only way out.
	inBO := newEventChat(t, s, boID, "[Channel] working chat")
	var userWS struct {
		ID string `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/workspaces", map[string]string{"name": "Mine"}), &userWS)
	c.must(http.StatusForbidden, "PUT", "/api/conversations/"+inBO+"/workspace", map[string]any{"workspace_id": nil})
	c.must(http.StatusForbidden, "PUT", "/api/conversations/"+inBO+"/workspace", map[string]any{"workspace_id": userWS.ID})
	c.must(http.StatusForbidden, "POST", "/api/conversations/bulk/move", map[string]any{"ids": []string{plain, inBO}, "workspace_id": nil})
	if got := conversationWorkspace(t, s, inBO); got != boID {
		t.Fatalf("refused move-out changed the Back Office chat: %q", got)
	}
	if got := conversationWorkspace(t, s, plain); got != "" {
		t.Fatalf("refused batch changed the other chat: %q", got)
	}
	// A user message still promotes the chat out, the sanctioned exit.
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+inBO+"/messages", map[string]string{"content": "tell me more"})
	if got := conversationWorkspace(t, s, inBO); got != "" {
		t.Fatalf("replied chat still in workspace %q", got)
	}
}

// TestBackOfficePrune checks the sweeper deletes only old unpublished Back
// Office chats that no surviving object connects to: a chat with a user
// message or a visible assistant reply is kept (the listing rule), a chat
// whose only answer is the quiet sentinel is not.
func TestBackOfficePrune(t *testing.T) {
	// The bare harness runs no background loops, so the waker's startup
	// sweep cannot claim a fixture's undelivered event and open a run row
	// mid-test; the fixtures below are fully deterministic.
	app := startAppBare(t, t.TempDir())
	ctx := context.Background()
	boID := backOfficeIDOf(t, app.DB)
	db := app.DB

	// old backdates a chat beyond the cutoff; the cutoff itself is a day ago.
	old := func(id string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE conversations SET created_at = '2020-01-01T00:00:00Z' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE inbox_messages SET delivered = 1 WHERE conversation_id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := time.Now().UTC().Add(-24 * time.Hour)

	plain := newEventChatDB(t, db, boID, "[Channel] old working chat")
	old(plain)
	withUser := newEventChatDB(t, db, boID, "[Channel] chat the user replied to")
	old(withUser)
	if _, err := db.Exec(`INSERT INTO conversation_turns(conversation_id, kind, content, name, created_at) VALUES (?, 'user', 'hi', '', 'now')`, withUser); err != nil {
		t.Fatal(err)
	}
	// A chat where the agent wrote a visible answer but the user never
	// replied is listed, so the sweeper keeps it too (the listing rule).
	withReply := newEventChatDB(t, db, boID, "[Channel] chat with a visible answer")
	old(withReply)
	if _, err := db.Exec(`INSERT INTO conversation_turns(conversation_id, kind, content, name, created_at) VALUES (?, 'assistant', 'The report is ready.', '', 'now')`, withReply); err != nil {
		t.Fatal(err)
	}
	// A chat whose only answer is the quiet sentinel said nothing visible, so
	// it is pruned like an event-only chat.
	withQuietReply := newEventChatDB(t, db, boID, "[Channel] chat with only a quiet answer")
	old(withQuietReply)
	if _, err := db.Exec(`INSERT INTO conversation_turns(conversation_id, kind, content, name, created_at) VALUES (?, 'assistant', 'NO_REPLY', '', 'now')`, withQuietReply); err != nil {
		t.Fatal(err)
	}
	withMessage := newEventChatDB(t, db, boID, "[Channel] chat linked to a message")
	old(withMessage)
	if _, err := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, auth, created_at, updated_at)
		VALUES ('p', 'i', 'in', 'received', '[]', '', 'b', '[]', '', '', 'in-key-prune', '', '', ?, 0, '', 'now', 'now')`, withMessage); err != nil {
		t.Fatal(err)
	}
	withTimer := newEventChatDB(t, db, boID, "[Channel] chat with a timer")
	old(withTimer)
	if _, err := db.Exec(`INSERT INTO timers(instance_id, conversation_id, operation, args_json, title, run_at, every_seconds, status, attempts, detail, created_by, created_at, updated_at, local_time, time_zone)
		VALUES (NULL, ?, 'reminder', '{"text":"x"}', 'T', '2030-01-01T12:00:00Z', 0, 'pending', 0, '', 'agent', 'now', 'now', '', '')`, withTimer); err != nil {
		t.Fatal(err)
	}
	withWorker := newEventChatDB(t, db, boID, "[Channel] chat with a worker")
	old(withWorker)
	if _, err := db.Exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
		VALUES ('w-prune', '', '', '', '', 1, 1, 'completed', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO worker_origins(worker_id, conversation_id) VALUES ('w-prune', ?)`, withWorker); err != nil {
		t.Fatal(err)
	}
	running := newEventChatDB(t, db, boID, "[Channel] chat mid-run")
	old(running)
	if _, err := db.Exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', '', 'test')`, running); err != nil {
		t.Fatal(err)
	}
	recent := newEventChatDB(t, db, boID, "[Channel] fresh working chat")
	pending := newEventChatDB(t, db, boID, "[Reminder] old unseen event")
	if _, err := db.Exec(`UPDATE conversations SET created_at = '2020-01-01T00:00:00Z' WHERE id = ?`, pending); err != nil {
		t.Fatal(err)
	}
	outside := newEventChatDB(t, db, "", "[Channel] old chat outside the Back Office")
	old(outside)

	deleted, err := app.pruneBackOffice(ctx, cutoff)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted %d chats, want 2 (the unconnected one and the quiet-answer one)", deleted)
	}
	exists := func(id string) bool {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM conversations WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if exists(plain) {
		t.Error("old unconnected Back Office chat was not pruned")
	}
	if exists(withQuietReply) {
		t.Error("chat with only a quiet NO_REPLY answer was not pruned")
	}
	for name, id := range map[string]string{"user turn": withUser, "visible reply": withReply, "message": withMessage, "timer": withTimer, "worker": withWorker, "running": running, "recent": recent, "pending event": pending, "outside": outside} {
		if !exists(id) {
			t.Errorf("chat connected by %s was pruned", name)
		}
	}
}

// TestBackOfficePruneRechecksCandidates simulates a change after the candidate
// scan and verifies cleanup uses current workspace, replies and connections.
func TestBackOfficePruneRechecksCandidates(t *testing.T) {
	// The bare harness runs no background loops, so the waker's startup
	// sweep cannot claim the fixture's undelivered event and open a run row
	// between the event insert and the delivered = 1 update, which is what
	// made this test flaky.
	app := startAppBare(t, t.TempDir())
	ctx := context.Background()
	db := app.DB
	boID := backOfficeIDOf(t, db)
	cutoff := time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
	for _, change := range []string{
		`UPDATE conversations SET workspace_id = NULL WHERE id = ?`,
		`INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES (?, 'assistant', '', 'A reply', 'now')`,
		`INSERT INTO conversations(origin_chat_id,id,created_at) VALUES (?, 'follow-up', 'now')`,
	} {
		id := newEventChatDB(t, db, boID, "[Timer] Work")
		if _, err := db.Exec(`UPDATE inbox_messages SET delivered = 1 WHERE conversation_id = ?`, id); err != nil {
			t.Fatal(err)
		}
		var candidate bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM conversations c WHERE c.id = ? AND `+backOfficePrunableWhere+`)`, id, cutoff).Scan(&candidate); err != nil || !candidate {
			t.Fatalf("expected candidate before change: eligible %v, err %v", candidate, err)
		}
		if _, err := db.Exec(change, id); err != nil {
			t.Fatal(err)
		}
		if deleted, err := app.pruneBackOfficeChat(ctx, id, cutoff); err != nil || deleted {
			t.Fatalf("changed candidate: deleted %v, err %v", deleted, err)
		}
	}
}

// TestTimerFireOpensBackOfficeChat checks a reminder fire opens a fresh chat
// in the Back Office carrying the reminder text, through the app's wiring of
// the timer service to the trigger pathway.
func TestTimerFireOpensBackOfficeChat(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)

	tm, err := s.app.timers.Create(ctx, timers.CreateInput{ConversationID: "origin", Text: "stand up", Title: "Standup",
		RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	// Make the timer due within the grace period so it fires without review.
	if _, err := s.app.DB.Exec(`UPDATE timers SET run_at=? WHERE id=?`,
		time.Now().UTC().Format(time.RFC3339), tm.ID); err != nil {
		t.Fatal(err)
	}
	s.app.timers.Kick()
	eventually(t, "on-time reminder fired", func() bool {
		got, err := s.app.timers.Get(ctx, tm.ID)
		return err == nil && got.Status == timers.StatusDone
	})
	// The fire opened a fresh Back Office chat carrying the reminder text.
	var id, workspace string
	if err := s.app.DB.QueryRow(`SELECT id, COALESCE(workspace_id, '') FROM conversations WHERE title = 'Reminder: Standup'`).Scan(&id, &workspace); err != nil {
		t.Fatalf("reminder chat: %v", err)
	}
	if workspace != boID {
		t.Fatalf("reminder chat workspace: %q", workspace)
	}
	var events int
	if err := s.app.DB.QueryRow(`SELECT count(*) FROM inbox_messages WHERE conversation_id = ? AND event = 1 AND content LIKE '%stand up%'`, id).Scan(&events); err != nil || events != 1 {
		t.Fatalf("reminder event: %d %v", events, err)
	}
}

// TestLateReminderOpensBackOfficeChat checks that a delayed reminder arrives
// in one event without a review offer, even when its originating chat is gone.
func TestLateReminderOpensBackOfficeChat(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	ctx := context.Background()
	boID := backOfficeID(t, s)

	tm, err := s.app.timers.Create(ctx, timers.CreateInput{ConversationID: "gone-chat", Text: "stand up", Title: "Standup",
		RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	// Make it due an hour ago, as if Falco was off, and ask the running loop
	// to look at the table again.
	if _, err := s.app.DB.Exec(`UPDATE timers SET run_at=? WHERE id=?`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), tm.ID); err != nil {
		t.Fatal(err)
	}
	s.app.timers.Kick()
	eventually(t, "the delayed reminder", func() bool {
		got, err := s.app.timers.Get(ctx, tm.ID)
		return err == nil && got.Status == timers.StatusDone
	})
	var chat, title string
	if err := s.app.DB.QueryRow(`SELECT id, title FROM conversations WHERE workspace_id = ?`, boID).Scan(&chat, &title); err != nil || title != "Reminder: Standup" {
		t.Fatalf("delayed reminder chat title = %q, %v", title, err)
	}
	var events int
	var text string
	if err := s.app.DB.QueryRow(`SELECT count(*), COALESCE(MAX(content), '') FROM inbox_messages WHERE conversation_id = ? AND event = 1`, chat).Scan(&events, &text); err != nil ||
		events != 1 || !strings.Contains(text, "was delayed") || !strings.Contains(text, "Standup: stand up") || strings.Contains(text, "timer_run") {
		t.Fatalf("delayed reminder events = %d, text = %q, %v", events, text, err)
	}
	var chats int
	if err := s.app.DB.QueryRow(`SELECT count(*) FROM conversations WHERE workspace_id = ?`, boID).Scan(&chats); err != nil || chats != 1 {
		t.Fatalf("Back Office chats = %d, %v", chats, err)
	}
}
