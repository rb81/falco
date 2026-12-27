// These tests cover the version 84 migration path: a database rewound to
// before the decision columns is upgraded without losing timer rows. Version
// 85 later removes the notices table and the notice_decision column again, so
// the end state keeps only timers.review_decision (see v85_migration_test.go).
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV84UpgradeFromRewind checks a database made before version 84 upgrades
// cleanly: the timer row survives, review_decision accepts a decision, and the
// notices table and notice_decision column that version 84 briefly added are
// gone again at the current version.
func TestV84UpgradeFromRewind(t *testing.T) {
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
	// Rewind to the version 83 state: drop the review decision column. The
	// notices table and the notice_decision column are already absent at the
	// current version, exactly as a database made before version 84 has them.
	for _, stmt := range []string{
		`ALTER TABLE timers DROP COLUMN review_decision`,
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
	// Version 85 removed what version 84 added, so both are absent now.
	assertV85Schema(t, db)
}
