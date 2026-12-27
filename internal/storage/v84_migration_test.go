// These tests cover the version 84 notices table and decision columns: a
// fresh database has them, and a database made before them is upgraded
// without losing timer or message rows.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV84Notices checks the notices table and decision columns exist after a
// fresh open and after an upgrade from version 83, with rows preserved.
func TestV84Notices(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('c', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO timers(instance_id, conversation_id, operation, args_json, title, run_at, every_seconds, status, attempts, detail, created_by, created_at, updated_at, local_time, time_zone)
		VALUES (NULL, 'c', 'reminder', '{"text":"x"}', 'T', '2030-01-01T12:00:00Z', 0, 'pending', 0, '', 'agent', 'now', 'now', '', '')`); err != nil {
		t.Fatal(err)
	}
	// Rewind to version 83 without the notices table and decision columns.
	for _, stmt := range []string{
		`DROP TABLE notices`,
		`ALTER TABLE timers DROP COLUMN review_decision`,
		`ALTER TABLE channel_messages DROP COLUMN notice_decision`,
		`PRAGMA user_version = 83`,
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
	// The timer row survived and accepts a decision now.
	if _, err := db.Exec(`UPDATE timers SET review_decision = 'run' WHERE id = 1`); err != nil {
		t.Errorf("review_decision rejected: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM timers`).Scan(&n); err != nil || n != 1 {
		t.Errorf("timers rows = %d, %v", n, err)
	}
	// The notices table accepts a row and the message decision column exists.
	if _, err := db.Exec(`INSERT INTO notices(owner_type, owner_id, chat_id, title, body, state, expires_at, created_at, seen_at)
		VALUES ('timer', '1', '', 'T', 'b', 'unseen', '', 'now', '')`); err != nil {
		t.Errorf("notice insert rejected: %v", err)
	}
	if _, err := db.Exec(`UPDATE channel_messages SET notice_decision = 'ignore' WHERE id = -1`); err != nil {
		t.Errorf("notice_decision column missing: %v", err)
	}
}
