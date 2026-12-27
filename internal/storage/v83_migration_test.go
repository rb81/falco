// These tests cover the version 83 timers rebuild that accepts the review
// status: a fresh database accepts it, and a database made before it keeps
// every timer and dependent row across the upgrade.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestV83TimerReviewStatus checks the review status is accepted after a fresh
// open and after an upgrade from the previous timers definition, and that the
// rebuild preserves timers and the rows that reference them.
func TestV83TimerReviewStatus(t *testing.T) {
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
	if _, err := db.Exec(`INSERT INTO channel_timer_files(timer_id, position, data) VALUES (1, 0, x'00')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO timer_outcomes(timer_id, run_at, conversation_id, outcome, message_id, delivered)
		VALUES (1, '2030-01-01T12:00:00Z', 'c', 'missed', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at, timer_id, timer_run_at)
		VALUES ('p', 'i', 'out', 'sent', '[]', '', 'b', '[]', '', '', 'k1', '', 'now', 'now', 1, '2030-01-01T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// Rewind the timers table to its pre-review definition, as a database made
	// before version 83 has it, inside one transaction like the migration runs.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rebuildTimersTable(ctx, tx, timersBeforeReviewDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 82`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The next open runs migrateV83 and rebuilds the table.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	// The review status is accepted now.
	if _, err := db.Exec(`UPDATE timers SET status='review' WHERE id=1`); err != nil {
		t.Errorf("review status rejected after the upgrade: %v", err)
	}
	// Every row and dependent reference survived the rebuild.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM timers`).Scan(&n); err != nil || n != 1 {
		t.Errorf("timers rows = %d (%v)", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM channel_timer_files WHERE timer_id=1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("channel_timer_files rows = %d (%v)", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM timer_outcomes WHERE timer_id=1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("timer_outcomes rows = %d (%v)", n, err)
	}
	var timerID sql.NullInt64
	if err := db.QueryRow(`SELECT timer_id FROM channel_messages WHERE idempotency_key='k1'`).Scan(&timerID); err != nil || !timerID.Valid || timerID.Int64 != 1 {
		t.Errorf("channel_messages timer link = %v (%v)", timerID, err)
	}
	// The due index is back and the stored definition accepts the review
	// status; later migrations may have added columns of their own.
	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='timers_due'`).Scan(&name); err != nil {
		t.Errorf("timers_due index missing: %v", err)
	}
	var def string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='timers'`).Scan(&def); err != nil {
		t.Errorf("timers definition unreadable: %v", err)
	} else if norm := normalizeSchema(def); !strings.Contains(norm, "'review'") || !strings.Contains(norm, "review_decision") {
		t.Errorf("timers definition not updated: %s", def)
	}
}
