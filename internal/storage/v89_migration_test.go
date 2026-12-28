// These tests cover the version 89 reply-trigger fix: a fresh database opens
// at version 89 without the trigger (the web server creates the bell's tables
// and triggers at start-up, from the same definition), a database that carries
// the old trigger — the notifications table exists because the web server ran
// on it — has the trigger replaced with the corrected one, and a rewound
// database that already carries the new trigger upgrades cleanly.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// oldNotifyAgentRepliedTrigger is the pre-v89 definition, kept here so the
// upgrade test can put a database into the old shape.
const oldNotifyAgentRepliedTrigger = `CREATE TRIGGER IF NOT EXISTS notify_agent_replied AFTER UPDATE OF state ON conversation_runs
WHEN old.state = 'running' AND new.state <> 'running'
BEGIN
	INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
	VALUES (
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'reply' ELSE 'reply_problem' END,
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'Falco has replied'
			ELSE 'Falco needs a look' END,
		COALESCE(NULLIF((SELECT title FROM conversations WHERE id = new.conversation_id), ''), 'A conversation'),
		'#/chat/' || new.conversation_id,
		new.conversation_id,
		strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;`

// notificationsTableV89 is the bell's table as the web server creates it; the
// migration tests need it to put a database into the "web server has run"
// shape without importing the web package.
const notificationsTableV89 = `CREATE TABLE IF NOT EXISTS notifications (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	body TEXT NOT NULL DEFAULT '',
	link TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	is_read INTEGER NOT NULL DEFAULT 0 CHECK(is_read IN (0, 1))
)`

// TestV94BackOfficeBellUpgrade clears old Back Office notifications and installs
// both shared triggers without touching the delivered message's notification.
func TestV94BackOfficeBellUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		notificationsTableV89,
		oldNotifyAgentRepliedTrigger,
		`CREATE TRIGGER notify_worker_done AFTER UPDATE OF status ON workers BEGIN SELECT 1; END`,
		`INSERT INTO conversations (id, created_at, workspace_id) SELECT 'working', 'now', id FROM workspaces WHERE system = 1`,
		`INSERT INTO conversations (id, created_at, origin_chat_id, automated_source) VALUES ('delivered', 'now', 'working', 'back_office')`,
		`INSERT INTO notifications (kind, title, created_at, conversation_id) VALUES
			('reply_problem','Working chat','now','working'), ('task_done','Worker','now','working'), ('reply','Delivered','now','delivered')`,
		`PRAGMA user_version = 93`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, want := range map[string]string{
		"notify_agent_replied": NotifyAgentRepliedTrigger,
		"notify_worker_done":   NotifyWorkerDoneTrigger,
	} {
		if got := triggerSQL(t, db, name); got != strings.TrimSuffix(strings.Replace(want, "IF NOT EXISTS ", "", 1), ";") {
			t.Errorf("%s not replaced: %s", name, got)
		}
	}
	var count int
	var remaining string
	if err := db.QueryRow(`SELECT count(*), COALESCE(max(conversation_id), '') FROM notifications`).Scan(&count, &remaining); err != nil || count != 1 || remaining != "delivered" {
		t.Fatalf("remaining notifications: %d, chat = %q, err = %v", count, remaining, err)
	}
}

// triggerSQL reads the stored definition of the reply trigger, "" when absent.
func triggerSQL(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var sql string
	err := db.QueryRow(`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?), '')`, name).Scan(&sql)
	if err != nil {
		t.Fatalf("read trigger: %v", err)
	}
	return sql
}

// TestV89FreshDatabase checks a fresh database opens at version 89 and carries
// no reply trigger yet: the bell's tables are web-server machinery, created at
// start-up from the same definition this migration installs.
func TestV89FreshDatabase(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	if sql := triggerSQL(t, db, "notify_agent_replied"); sql != "" {
		t.Errorf("fresh database carries the reply trigger before the web server ran: %s", sql)
	}
}

// TestV89UpgradeReplacesTrigger checks a database in the old shape — the
// notifications table and the old trigger, version 88 — upgrades to version 89
// with the corrected trigger, and that the corrected trigger stays silent for
// a quiet run while ringing for a real reply and for a run that needs
// attention.
func TestV89UpgradeReplacesTrigger(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Put the database into the version 88 shape with the web machinery.
	for _, stmt := range []string{
		notificationsTableV89,
		oldNotifyAgentRepliedTrigger,
		`PRAGMA user_version = 88`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	sql := triggerSQL(t, db, "notify_agent_replied")
	if !strings.Contains(sql, "new.outcome <> 'completed'") || !strings.Contains(sql, "ORDER BY t.id DESC") {
		t.Errorf("upgraded trigger is not the corrected definition: %s", sql)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'notify_agent_replied'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("reply triggers = %d, want exactly 1 (%v)", n, err)
	}

	// Behavior: a run that answered NO_REPLY stays silent, a real reply rings
	// the bell, and a failed run still asks for a look.
	run := func(id, answer, outcome string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO conversations(id, title, created_at) VALUES (?, 'Chat', 'now')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO conversation_runs(conversation_id, state, outcome, owner) VALUES (?, 'running', 'running', 'test')`, id); err != nil {
			t.Fatal(err)
		}
		if answer != "" {
			if _, err := db.Exec(`INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at) VALUES (?, 'assistant', '', ?, 'now')`, id, answer); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`UPDATE conversation_runs SET state = 'idle', outcome = ? WHERE conversation_id = ?`, outcome, id); err != nil {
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
	var kind string
	if err := db.QueryRow(`SELECT kind FROM notifications WHERE conversation_id = 'real'`).Scan(&kind); err != nil || kind != "reply" {
		t.Errorf("real reply notification kind = %q (%v)", kind, err)
	}
}

// TestV89RewindIdempotent checks a database rewound to version 88 that already
// carries the corrected trigger upgrades cleanly and keeps exactly one
// trigger with the same definition.
func TestV89RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		notificationsTableV89,
		NotifyAgentRepliedTrigger,
		`PRAGMA user_version = 88`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'notify_agent_replied'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("reply triggers = %d, want exactly 1 (%v)", n, err)
	}
	if sql := triggerSQL(t, db, "notify_agent_replied"); !strings.Contains(sql, "ORDER BY t.id DESC") {
		t.Errorf("rewound database lost the corrected trigger: %s", sql)
	}
}

// TestV91ReplyTriggerTrim upgrades a database that already installed the v89
// trigger and checks quiet, visible and failed runs with legacy whitespace.
func TestV91ReplyTriggerTrim(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v89Trigger := strings.NewReplacer(
		`trim(t.content, `+SQLTrimSpaceChars+`)`, `trim(t.content)`,
		`), '') NOT IN ('', 'NO_REPLY')`, `), 'NO_REPLY') <> 'NO_REPLY'`,
	).Replace(NotifyAgentRepliedTrigger)
	for _, stmt := range []string{notificationsTableV89, v89Trigger, `PRAGMA user_version=90`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, answer, outcome string
		want                int
	}{
		{"quiet", "\t\r\n\u0085\u00a0NO_REPLY\u2003\u2028\u3000", "completed", 0},
		{"blank", "\u2007 \t\n", "completed", 0},
		{"real", "\t\u00a0Report complete.\u3000\n", "completed", 1},
		{"zero-width", "\u200bNO_REPLY", "completed", 1},
		{"failed", "\u00a0NO_REPLY\n", "failed", 1},
	} {
		t.Run(tc.id, func(t *testing.T) {
			for _, q := range []struct {
				stmt string
				args []any
			}{
				{`INSERT INTO conversations(id,created_at) VALUES (?,'now')`, []any{tc.id}},
				{`INSERT INTO conversation_runs(conversation_id,state,outcome,owner) VALUES (?,'running','running','test')`, []any{tc.id}},
				{`INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at) VALUES (?,'assistant','',?,'now')`, []any{tc.id, tc.answer}},
				{`UPDATE conversation_runs SET state='idle',outcome=? WHERE conversation_id=?`, []any{tc.outcome, tc.id}},
			} {
				if _, err := db.Exec(q.stmt, q.args...); err != nil {
					t.Fatal(err)
				}
			}
			var got int
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE conversation_id=?`, tc.id).Scan(&got); err != nil || got != tc.want {
				t.Errorf("notifications = %d, want %d (%v)", got, tc.want, err)
			}
		})
	}
}
