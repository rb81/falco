// This file tests that deleting a chat leaves nothing of it behind. It fills
// every place a chat can write to (messages, workers and their logs and
// results, summaries, files, usage, notifications, reminders), deletes the chat
// through the API and then scans the whole database for the chat's ids and text.
// Records with their own home outside the chat (sent mail, contact changes,
// timers) must survive, unlinked.
package app

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
)

// leakScan counts, over every ordinary table and column, the rows whose text
// holds any of the needles. Full-text index shadow tables are skipped; they
// are rebuilt from the tables that are checked.
func leakScan(t *testing.T, db *sql.DB, needles ...string) map[string]int {
	t.Helper()
	ctx := context.Background()
	rows, err := db.QueryContext(ctx, `SELECT m.name, p.name FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE '%\_fts%' ESCAPE '\' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	type col struct{ table, name string }
	var cols []col
	for rows.Next() {
		var c col
		if err := rows.Scan(&c.table, &c.name); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	rows.Close()
	found := map[string]int{}
	for _, c := range cols {
		for _, n := range needles {
			var k int
			q := `SELECT count(*) FROM "` + c.table + `" WHERE instr(CAST("` + c.name + `" AS TEXT), ?) > 0`
			if err := db.QueryRowContext(ctx, q, n).Scan(&k); err != nil {
				t.Fatal(err)
			}
			if k > 0 {
				found[c.table+"."+c.name] += k
			}
		}
	}
	return found
}

// TestDeleteChatLeavesNothing deletes a fully populated chat, single and bulk,
// and checks that no table still holds its ids or private text.
func TestDeleteChatLeavesNothing(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	db := s.app.DB
	ctx := context.Background()
	const marker, worker, result, now = "PRIVATE-MARKER-TEXT", "w0000000000000000000000000000001", "r0000000000000000000000000000001", "2026-01-01T00:00:00Z"
	keep := func() string {
		var out struct{ ID string }
		decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &out)
		return out.ID
	}()
	chat := func() string {
		var out struct{ ID string }
		decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &out)
		return out.ID
	}()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO conversation_turns(conversation_id, kind, content, created_at) VALUES (?, 'user', ?, ?)`, chat, marker, now)
	exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at, summary)
		VALUES (?, ?, '', 'm', '[]', 1, 1, 'completed', ?, ?, ?)`, worker, marker, now, now, marker)
	exec(`INSERT INTO worker_origins(worker_id, conversation_id) VALUES (?, ?)`, worker, chat)
	exec(`INSERT INTO worker_events(worker_id, created_at, status, detail) VALUES (?, ?, 'completed', ?)`, worker, now, marker)
	exec(`INSERT INTO worker_call_logs(worker_id, kind, detail, created_at) VALUES (?, 'tool_result', ?, ?)`, worker, marker, now)
	exec(`INSERT INTO inbox_messages(worker_id, content, created_at) VALUES (?, ?, ?)`, worker, marker, now)
	exec(`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated) VALUES (?, ?, 'search', ?, 1, 1, 0, 0)`, result, worker, now)
	exec(`INSERT INTO content_items(kind, ref, title, bytes, chunk_count, truncated, created_at) VALUES ('result', ?, ?, 1, 0, 0, ?)`, result, marker, now)
	exec(`UPDATE workers SET result_id = ? WHERE id = ?`, result, worker)
	exec(`INSERT INTO artifacts(id, worker_id, result_id, kind, mime, size, sha256, data, created_at) VALUES ('a1', ?, ?, 'image', 'image/png', 1, ?, x'00', ?)`,
		worker, result, strings.Repeat("0", 64), now)
	exec(`INSERT INTO context_summaries(key, scope, text, created_at) VALUES ('k1', ?, ?, ?), ('k2', ?, ?, ?)`,
		"worker:"+worker, marker, now, "conversation:"+chat, marker, now)
	exec(`INSERT INTO context_summary_sources(summary_id, position, ref) SELECT id, 0, ? FROM context_summaries`, marker)
	exec(`INSERT INTO model_usage(conversation_id, worker_id, model, input_tokens, output_tokens, created_at) VALUES (?, '', 'm', 1, 1, ?), ('', ?, 'm', 1, 1, ?)`, chat, now, worker, now)
	exec(`INSERT INTO cards(id, conversation_id, source, html, height, data, created_at) VALUES (?, ?, 's', ?, 40, '{}', ?)`, strings.Repeat("c", 32), chat, marker, now)
	exec(`INSERT INTO notifications(kind, title, body, link, conversation_id, created_at) VALUES ('reply', 't', ?, '', ?, ?)`, marker, chat, now)
	exec(`INSERT INTO conversation_seen(conversation_id, turn_id) VALUES (?, 1)`, chat)
	exec(`INSERT INTO conversation_autopilot(conversation_id, enabled, max_tokens, max_seconds, started_at) VALUES (?, 1, 1, 1, ?)`, chat, now)
	// The timer's run_at is far future so the running timer loop never fires
	// it during the test.
	exec(`INSERT INTO timers(conversation_id, operation, args_json, title, run_at, status, detail, created_by, created_at, updated_at)
		VALUES (?, 'remind', '{}', 'kept reminder', '2099-01-01T00:00:00Z', 'pending', '', 'agent', ?, ?)`, chat, now, now)
	exec(`INSERT INTO attachments(id, conversation_id, name, kind, mime, size, sha256, result_id, created_at) VALUES ('up1', ?, ?, 'pdf', 'application/pdf', 1, ?, 'ur1', ?)`,
		chat, marker, strings.Repeat("0", 64), now)
	exec(`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated) VALUES ('ur1', 'upload:up1', 'pdf', ?, 1, 1, 0, 0)`, now)
	// Plugin-owned records: they must stay, without the link to the chat.
	exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref,
		idempotency_key, detail, created_at, updated_at, conversation_id) VALUES ('p', 'i', 'out', 'sent', '[]', 's', 'mail body', '[]', '', '', 'idem1', '', ?, ?, ?)`, now, now, chat)
	exec(`INSERT INTO contact_changes(action, person_id, summary, changes_json, status, created_at, conversation_id) VALUES ('edit', 1, 's', '{}', 'pending', ?, ?)`, now, chat)

	c.must(http.StatusNoContent, "DELETE", "/api/conversations/"+chat, nil)

	if got := leakScan(t, db, chat, worker, result, marker); len(got) != 0 {
		t.Fatalf("the deleted chat left data behind: %v", got)
	}
	var kept, linked int
	exec2 := func(q string, dst *int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	exec2(`SELECT count(*) FROM channel_messages WHERE body = 'mail body' AND conversation_id = ''`, &kept)
	exec2(`SELECT count(*) FROM contact_changes WHERE conversation_id = ''`, &linked)
	if kept != 1 || linked != 1 {
		t.Fatalf("plugin records were not kept and unlinked: %d, %d", kept, linked)
	}
	// The chat's timer survives the deletion, unlinked, with its schedule.
	exec2(`SELECT count(*) FROM timers WHERE title = 'kept reminder' AND conversation_id = ''`, &kept)
	if kept != 1 {
		t.Fatalf("the chat's timer did not survive unlinked: %d", kept)
	}
	// Another chat is untouched.
	exec2(`SELECT count(*) FROM conversations WHERE id = '`+keep+`'`, &kept)
	if kept != 1 {
		t.Fatal("deleting one chat removed another")
	}
}

// TestCleanLeftoverData removes the data an older delete left behind: a chat
// row is dropped by hand while its workers, summaries, thoughts, markers and
// reminders stay, then the clean-up job must remove all of it and leave other
// chats alone. Records that survive a chat — timers and plugin-owned records —
// stay, unlinked. Deletion job rows are not counted as leftovers.
func TestCleanLeftoverData(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	db := s.app.DB
	ctx := context.Background()
	const marker, worker, now = "LEFTOVER-MARKER-TEXT", "w0000000000000000000000000000002", "2026-01-01T00:00:00Z"
	var chat, keep struct{ ID string }
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &chat)
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &keep)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at, summary)
		VALUES (?, ?, '', 'm', '[]', 1, 1, 'completed', ?, ?, ?)`, worker, marker, now, now, marker)
	exec(`INSERT INTO worker_origins(worker_id, conversation_id) VALUES (?, ?)`, worker, chat.ID)
	exec(`INSERT INTO context_summaries(key, scope, text, created_at) VALUES ('k1', ?, ?, ?)`, "worker:"+worker, marker, now)
	exec(`INSERT INTO notifications(kind, title, body, link, conversation_id, created_at) VALUES ('reply', ?, ?, '', ?, ?)`, marker, marker, chat.ID, now)
	exec(`INSERT INTO conversation_seen(conversation_id, turn_id) VALUES (?, 1)`, chat.ID)
	// A finished task with no chat, as the old delete left it.
	const loose = "w0000000000000000000000000000003"
	exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at, summary)
		VALUES (?, ?, '', 'm', '[]', 1, 1, 'completed', ?, ?, ?)`, loose, marker, now, now, marker)
	// Each new leftover source alone, so discovery of each is checked.
	thoughtOnly, summaryOnly, timerOnly := "c-thought-only", "c-summary-only", "c-timer-only"
	pluginTimerOnly, channelOnly, contactOnly := "c-plugin-timer-only", "c-channel-only", "c-contact-only"
	exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('leftover-plugin', '1', 'channel', zeroblob(32), '', '{}', 0, ?)`, now)
	exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at)
		VALUES ('leftover-inst', 'leftover-plugin', '1', 'Leftover', 1, 1, '{}', zeroblob(32), ?, ?)`, now, now)
	exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES (?, 1, ?, ?)`, thoughtOnly, marker, now)
	exec(`INSERT INTO context_summaries(key, scope, text, created_at) VALUES ('k2', ?, ?, ?)`, "conversation:"+summaryOnly, marker, now)
	// Both timers' run_at is far future so the running timer loop never fires
	// them during the test.
	exec(`INSERT INTO timers(conversation_id, operation, args_json, title, run_at, status, detail, created_by, created_at, updated_at)
		VALUES (?, 'reminder', '{}', 'leftover reminder', '2099-01-01T00:00:00Z', 'pending', '', 'agent', ?, ?)`, timerOnly, now, now)
	exec(`INSERT INTO timers(instance_id, conversation_id, operation, args_json, title, run_at, status, detail, created_by, created_at, updated_at)
		VALUES ('leftover-inst', ?, 'send', '{}', 'plugin timer', '2099-01-01T00:00:00Z', 'pending', '', 'agent', ?, ?)`, pluginTimerOnly, now, now)
	exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref,
		idempotency_key, detail, created_at, updated_at, conversation_id) VALUES ('leftover-plugin', 'leftover-inst', 'out', 'sent', '[]', 's', 'mail body', '[]', '', '', 'leftover-idem', '', ?, ?, ?)`, now, now, channelOnly)
	exec(`INSERT INTO contact_changes(action, person_id, summary, changes_json, status, plugin_id, created_at, conversation_id) VALUES ('edit', 1, 'contact change', '{}', 'pending', 'leftover-plugin', ?, ?)`, now, contactOnly)
	// A deletion job row names a chat too, but it is the job's own record and
	// must not be discovered as leftover chat data.
	ghostJob := strings.Repeat("j", 32)
	exec(`INSERT INTO deletion_jobs(id, created_at) VALUES (?, '2099-01-01T00:00:00Z')`, ghostJob)
	exec(`INSERT INTO deletion_items(job_id, conversation_id, state) VALUES (?, 'c-job-row', 'done')`, ghostJob)
	// Simulate the old delete: only the chat row goes.
	exec(`PRAGMA foreign_keys = OFF`)
	exec(`DELETE FROM conversations WHERE id = ?`, chat.ID)
	exec(`DELETE FROM worker_origins WHERE worker_id = ?`, worker)
	exec(`PRAGMA foreign_keys = ON`)

	var n struct{ Chats int }
	decode(t, c.must(http.StatusOK, "GET", "/api/deletions/leftover", nil), &n)
	if n.Chats != 9 { // the chat, its unlinked task, the loose task and six single-source leftovers
		t.Fatalf("leftover items: %d", n.Chats)
	}
	var job struct{ ID string }
	decode(t, c.must(http.StatusAccepted, "POST", "/api/deletions/leftover", nil), &job)
	eventually(t, "the clean-up job", func() bool {
		var st struct{ Pending, Done int }
		decode(t, c.must(http.StatusOK, "GET", "/api/deletions/"+job.ID, nil), &st)
		return st.Pending == 0 && st.Done == 9
	})
	// The job's own list of ids is kept for a day so progress can be read.
	got := leakScan(t, db, chat.ID, worker, loose, thoughtOnly, summaryOnly, timerOnly, pluginTimerOnly, channelOnly, contactOnly, marker)
	delete(got, "deletion_items.conversation_id")
	if len(got) != 0 {
		t.Fatalf("leftover data remains: %v", got)
	}
	// Timers survive, unlinked; plugin records stay, unlinked.
	var kept, linked int
	exec2 := func(q string, dst *int, args ...any) {
		t.Helper()
		if err := db.QueryRowContext(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec2(`SELECT count(*) FROM timers WHERE title = 'leftover reminder' AND conversation_id = ''`, &kept)
	exec2(`SELECT count(*) FROM timers WHERE title = 'plugin timer' AND conversation_id = ''`, &linked)
	if kept != 1 || linked != 1 {
		t.Fatalf("timers after clean-up: local %d, plugin %d", kept, linked)
	}
	exec2(`SELECT count(*) FROM channel_messages WHERE body = 'mail body' AND conversation_id = ''`, &linked)
	exec2(`SELECT count(*) FROM contact_changes WHERE summary = 'contact change' AND conversation_id = ''`, &kept)
	if kept != 1 || linked != 1 {
		t.Fatalf("plugin records after clean-up: channel %d, contact %d", linked, kept)
	}
	exec2(`SELECT count(*) FROM deletion_items WHERE conversation_id = 'c-job-row'`, &kept)
	if kept != 1 {
		t.Fatalf("deletion job row was removed: %d", kept)
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/deletions/leftover", nil), &n)
	if n.Chats != 0 {
		t.Fatalf("leftover items after clean-up: %d", n.Chats)
	}
	c.must(http.StatusNotFound, "POST", "/api/deletions/leftover", nil)
	if _, ok := convWorkspaces(t, c)[keep.ID]; !ok {
		t.Fatal("clean-up removed another chat")
	}
}
