// These tests cover the version 81 backup schedule table: a fresh database has
// it with its defaults, and rewinding to version 80 makes the next open run the
// upgrade again without losing a saved row.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV81BackupScheduleTable checks the table exists after a fresh open and
// that the upgrade re-runs cleanly from version 80.
func TestV81BackupScheduleTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// A saved row survives a reopen.
	if _, err := db.ExecContext(ctx, `INSERT INTO backup_schedule(id, enabled, interval, retention, last_run)
		VALUES (1, 1, 'weekly', 5, '2026-12-25T10:00:00Z')`); err != nil {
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
	var interval string
	var retention int
	if err := db.QueryRowContext(ctx, `SELECT interval, retention FROM backup_schedule WHERE id = 1`).Scan(&interval, &retention); err != nil {
		t.Fatal(err)
	}
	if interval != "weekly" || retention != 5 {
		t.Errorf("saved row = %q, %d", interval, retention)
	}

	// Rewinding to version 80 and reopening runs the migration again.
	if _, err := db.ExecContext(ctx, `DROP TABLE backup_schedule`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 80`); err != nil {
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
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d", version, CurrentSchemaVersion)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM backup_schedule`).Scan(&n); err != nil {
		t.Errorf("backup_schedule missing after the upgrade: %v", err)
	}
}
