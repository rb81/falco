// These tests cover the version 85 removal of the notices table and the
// channel_messages.notice_decision column: a fresh database has neither, a
// database made at version 84 loses them without losing its timer and message
// rows, and a rewound database that already lacks them upgrades cleanly.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestV85DropsNotices checks the notices table and the notice_decision column
// are gone after a fresh open and after an upgrade from version 84, with the
// timer review decision and the dependent rows preserved.
func TestV85DropsNotices(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// A fresh database has neither the table nor the column.
	assertV85Schema(t, db)
	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('c', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO timers(instance_id, conversation_id, operation, args_json, title, run_at, every_seconds, status, attempts, detail, created_by, created_at, updated_at, local_time, time_zone)
		VALUES (NULL, 'c', 'reminder', '{"text":"x"}', 'T', '2030-01-01T12:00:00Z', 0, 'pending', 0, '', 'agent', 'now', 'now', '', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at, timer_id, timer_run_at)
		VALUES ('p', 'i', 'out', 'sent', '[]', '', 'b', '[]', '', '', 'k1', '', 'now', 'now', 1, '2030-01-01T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// Rewind to the version 84 state: recreate the notices table with a row
	// and the notice_decision column, as version 84 left them.
	for _, stmt := range []string{
		`CREATE TABLE notices (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			owner_type TEXT NOT NULL CHECK(length(owner_type) BETWEEN 1 AND 32),
			owner_id TEXT NOT NULL CHECK(length(owner_id) BETWEEN 1 AND 128),
			chat_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL CHECK(length(title) <= 200),
			body TEXT NOT NULL CHECK(length(body) <= 2000),
			state TEXT NOT NULL DEFAULT 'unseen' CHECK(state IN ('unseen', 'seen')),
			expires_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			seen_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO notices(owner_type, owner_id, chat_id, title, body, state, expires_at, created_at, seen_at)
			VALUES ('timer', '1', '', 'T', 'b', 'unseen', '', 'now', '')`,
		`ALTER TABLE channel_messages ADD COLUMN notice_decision TEXT NOT NULL DEFAULT ''`,
		`UPDATE timers SET review_decision = 'run' WHERE id = 1`,
		`PRAGMA user_version = 84`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The next open runs migrateV85 and drops what version 84 added.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	assertV85Schema(t, db)
	// The timer row, its review decision and the message row survived.
	var decision string
	if err := db.QueryRow(`SELECT review_decision FROM timers WHERE id = 1`).Scan(&decision); err != nil || decision != "run" {
		t.Errorf("review_decision = %q (%v)", decision, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM timers`).Scan(&n); err != nil || n != 1 {
		t.Errorf("timers rows = %d (%v)", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM channel_messages`).Scan(&n); err != nil || n != 1 {
		t.Errorf("channel_messages rows = %d (%v)", n, err)
	}
}

// TestV85RewindIdempotent checks a database rewound to version 84 that already
// lacks the notices table and the notice_decision column upgrades cleanly.
func TestV85RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 84`); err != nil {
		t.Fatal(err)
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
	assertV85Schema(t, db)
}

// assertV85Schema checks the notices table and the notice_decision column are
// absent and the timers.review_decision column is present.
func assertV85Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='notices'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("notices table count = %d (%v)", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('channel_messages') WHERE name='notice_decision'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("notice_decision column count = %d (%v)", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('timers') WHERE name='review_decision'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("review_decision column count = %d (%v)", n, err)
	}
}
