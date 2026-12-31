// Tests for in-app notifications and the conversation list states: a finished
// reply creates a notification, the chat needs attention until it is seen, and
// notifications can be marked read and deleted. Further tests cover the reply
// trigger's corrected rule — quiet runs stay silent — and that the trigger the
// web server installs at start-up is the same definition the schema v89
// migration installs on existing databases.
package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/storage"
)

// TestNotificationsAndAttention runs one chat and checks the reply
// notification, the "attention" list state, and every notification action.
func TestNotificationsAndAttention(t *testing.T) {
	var calls atomic.Int64
	provider := fakeProvider(t, &calls)
	defer provider.Close()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	id := chat(t, c, "please look something up")
	waitFor(t, c, id, "All done")

	type list struct {
		Notifications []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
			Read bool   `json:"read"`
		} `json:"notifications"`
		Unread int `json:"unread"`
	}
	read := func() list {
		var l list
		if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/notifications", nil)), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	// The reply and worker notifications are written as the run finishes, in
	// no fixed order, so wait for both and look the reply up by kind.
	var l list
	for i := 0; i < 100; i++ {
		l = read()
		found := false
		for _, n := range l.Notifications {
			found = found || n.Kind == "reply"
		}
		if found {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	replyAt := func(l list) int {
		for i, n := range l.Notifications {
			if n.Kind == "reply" {
				return i
			}
		}
		t.Fatalf("no reply notification: %+v", l)
		return -1
	}
	if l.Unread == 0 || l.Notifications[replyAt(l)].Read {
		t.Fatalf("want an unread reply notification, got %+v", l)
	}
	replyID := l.Notifications[replyAt(l)].ID

	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, `"display":"attention"`) {
		t.Fatalf("chat should need attention: %s", got)
	}
	c.must(http.StatusOK, "POST", "/api/conversations/"+id+"/seen", nil)
	if got := c.must(http.StatusOK, "GET", "/api/conversations", nil); !strings.Contains(got, `"display":"idle"`) {
		t.Fatalf("seen chat should be idle: %s", got)
	}
	if l = read(); !l.Notifications[replyAt(l)].Read {
		t.Fatalf("viewing the chat should read its reply notification: %+v", l)
	}

	// A finished task cannot be resumed; only limit-hit or interrupted ones can.
	if ws := workerList(t, c); len(ws) > 0 {
		c.must(http.StatusConflict, "POST", "/api/workers/"+ws[0].ID+"/resume", nil)
		c.must(http.StatusOK, "GET", "/api/workers/"+ws[0].ID+"/usage", nil)
	}

	c.must(http.StatusOK, "POST", "/api/notifications/read-all", nil)
	before := len(read().Notifications)
	c.must(http.StatusOK, "DELETE", "/api/notifications/"+strconv.FormatInt(replyID, 10), nil)
	l = read()
	if len(l.Notifications) != before-1 {
		t.Fatalf("notification should be deleted: %+v", l)
	}
	for _, n := range l.Notifications {
		if n.ID == replyID {
			t.Fatalf("deleted notification is still listed: %+v", l)
		}
	}
	c.must(http.StatusOK, "DELETE", "/api/notifications", nil)
	if l = read(); len(l.Notifications) != 0 {
		t.Fatalf("delete all should empty the bell: %+v", l)
	}
}

// normSQL collapses whitespace and drops the clauses SQLite does not store
// (IF NOT EXISTS, the trailing semicolon) so two writings of the same
// statement compare equal.
func normSQL(s string) string {
	s = strings.ReplaceAll(s, "IF NOT EXISTS ", "")
	s = strings.TrimSuffix(strings.TrimSpace(s), ";")
	return strings.Join(strings.Fields(s), " ")
}

// TestBellTriggerMatchesMigration checks the trigger the web server installed
// at start-up is exactly the definition the schema v89 migration installs, so
// fresh and upgraded databases behave the same.
func TestBellTriggerMatchesMigration(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	var sql string
	if err := s.app.DB.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'notify_agent_replied'`).Scan(&sql); err != nil {
		t.Fatalf("read trigger: %v", err)
	}
	if normSQL(sql) != normSQL(storage.NotifyAgentRepliedTrigger) {
		t.Errorf("start-up trigger differs from the migration's definition:\n%s", sql)
	}
}

// TestBackOfficeActivityDoesNotRing checks both sources of automatic bell
// entries, including failures, without suppressing a global worker outcome.
func TestBackOfficeActivityDoesNotRing(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	working := newEventChat(t, s, backOfficeID(t, s), "[Timer] working chat")
	db := s.app.DB
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Mark the event delivered before inserting the run row, so the background
	// inbox loop cannot claim the event and create its own run row first (the
	// same setup the back-office tests use).
	exec(`UPDATE inbox_messages SET delivered = 1 WHERE conversation_id = ?`, working)
	exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', 'running', 'test')`, working)
	exec(`UPDATE conversation_runs SET state = 'idle', outcome = 'failed' WHERE conversation_id = ?`, working)
	for _, worker := range []string{"back-office-worker", "global-worker"} {
		exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES (?, 'Work', '', 'm', '[]', 1, 1, 'running', 'now', 'now')`, worker)
	}
	exec(`INSERT INTO worker_origins(worker_id, conversation_id) VALUES ('back-office-worker', ?)`, working)
	exec(`UPDATE workers SET status = 'limit_reached' WHERE id = 'back-office-worker'`)
	exec(`UPDATE workers SET status = 'completed' WHERE id = 'global-worker'`)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE conversation_id = ?`, working).Scan(&count); err != nil || count != 0 {
		t.Fatalf("Back Office bell entries = %d, err = %v", count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE kind = 'task_done' AND link = '#/tasks/global-worker'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("global worker bell entries = %d, err = %v", count, err)
	}
}

// TestBellQuietRunsStaySilent checks the reply trigger: a run that answered
// the NO_REPLY sentinel rings no bell — not even when an older real reply
// exists in the same chat — while a real reply and a failed run do ring it.
func TestBellQuietRunsStaySilent(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	db := s.app.DB
	ctx := context.Background()

	// run simulates one run on a fresh chat: claim, optional answer, release.
	run := func(id, answer, outcome string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO conversations(id, title, created_at) VALUES (?, 'Chat', 'now')`, id); err != nil {
			t.Fatal(err)
		}

		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', 'running', 'test')`, id); err != nil {
			t.Fatal(err)
		}
		if answer != "" {
			if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES (?, 'assistant', '', ?, 'now')`, id, answer); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, `UPDATE conversation_runs SET state = 'idle', outcome = ? WHERE conversation_id = ?`, outcome, id); err != nil {
			t.Fatal(err)
		}
	}
	count := func(id string) int {
		t.Helper()
		var c int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM notifications WHERE conversation_id = ?`, id).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	run("quiet", "NO_REPLY", "completed")
	run("real", "The report is ready.", "completed")
	run("failed", "", "failed")
	if got := count("quiet"); got != 0 {
		t.Errorf("quiet run rang the bell %d times", got)
	}
	if got := count("real"); got != 1 {
		t.Errorf("real reply rang the bell %d times, want 1", got)
	}
	if got := count("failed"); got != 1 {
		t.Errorf("failed run rang the bell %d times, want 1 (it needs a look)", got)
	}

	// A quiet run on a chat with an older real reply also stays silent: the
	// trigger looks at the run's own newest answer, not at any old turn.
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(id, title, created_at) VALUES ('stale', 'Chat', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES ('stale', 'assistant', '', 'Earlier answer.', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES ('stale', 'running', 'running', 'test')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES ('stale', 'assistant', '', 'NO_REPLY', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversation_runs SET state = 'idle', outcome = 'completed' WHERE conversation_id = 'stale'`); err != nil {
		t.Fatal(err)
	}
	if got := count("stale"); got != 0 {
		t.Errorf("quiet run after an older reply rang the bell %d times", got)
	}

	// The bell the browser reads carries the reply with its link to the chat.
	var list struct {
		Notifications []struct {
			Kind         string `json:"kind"`
			Link         string `json:"link"`
			Conversation string `json:"conversation_id"`
		} `json:"notifications"`
	}
	decode(t, s.c.must(http.StatusOK, "GET", "/api/notifications", nil), &list)
	var found bool
	for _, n := range list.Notifications {
		if n.Conversation == "real" {
			found = true
			if n.Kind != "reply" || n.Link != "#/chat/real" {
				t.Errorf("reply notification: kind %q link %q", n.Kind, n.Link)
			}
		}
		if n.Conversation == "quiet" || n.Conversation == "stale" {
			t.Errorf("quiet chat %s appears in the bell", n.Conversation)
		}
	}
	if !found {
		t.Error("real reply is missing from the bell")
	}
}

// TestBackOfficeUndeliveredReplyRings checks the one Back Office case that
// rings the bell: a run in a working chat linked to received mail ends with a
// visible reply but nothing was ever delivered to the user (no message_user
// chat, no sent reply — conversations.user_delivered = 0). The reply would
// otherwise stay invisible, so the bell points at the chat. A delivered chat,
// a quiet NO_REPLY run and a working chat with no linked mail stay silent.
func TestBackOfficeUndeliveredReplyRings(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	db := s.app.DB
	boID := backOfficeID(t, s)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(id string) int {
		t.Helper()
		var c int
		if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE conversation_id = ?`, id).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// runBO simulates one run on a fresh Back Office working chat: claim the
	// run, store the given answer as the newest assistant turn, release the
	// run. When mail is true, a received channel message is linked to the chat.
	runBO := func(name, answer string, mail, delivered bool) string {
		t.Helper()
		id := newEventChat(t, s, boID, "[Channel] A new message arrived.")
		exec(`UPDATE inbox_messages SET delivered = 1 WHERE conversation_id = ?`, id)
		if mail {
			exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, auth, created_at, updated_at)
				VALUES ('p', 'i', 'in', 'received', '[]', '', 'body', '[]', '', '', ?, '', '', ?, 0, '', 'now', 'now')`, "key-"+name, id)
		}
		if delivered {
			exec(`UPDATE conversations SET user_delivered = 1 WHERE id = ?`, id)
		}
		exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', 'running', 'test')`, id)
		if answer != "" {
			exec(`INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES (?, 'assistant', '', ?, 'now')`, id, answer)
		}
		exec(`UPDATE conversation_runs SET state = 'idle', outcome = 'completed' WHERE conversation_id = ?`, id)
		return id
	}

	if id := runBO("undelivered", "Here is what the email said.", true, false); count(id) != 1 {
		t.Errorf("mail-linked Back Office chat with a visible undelivered reply rang %d times, want 1", count(id))
	}
	if id := runBO("delivered", "Here is what the email said.", true, true); count(id) != 0 {
		t.Errorf("delivered Back Office chat rang %d times, want 0", count(id))
	}
	if id := runBO("quiet", "NO_REPLY", true, false); count(id) != 0 {
		t.Errorf("quiet NO_REPLY Back Office run rang %d times, want 0", count(id))
	}
	if id := runBO("timer", "A reminder answer.", false, false); count(id) != 0 {
		t.Errorf("Back Office chat without linked mail rang %d times, want 0", count(id))
	}
}
