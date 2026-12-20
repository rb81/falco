// These tests cover the version 57 timer metadata migration and rollback.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV57PreservesLegacyTimers checks upgrading, reopening and default values.
func TestV57PreservesLegacyTimers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`ALTER TABLE timers DROP COLUMN local_time`,
		`ALTER TABLE timers DROP COLUMN time_zone`,
		`INSERT INTO timers(conversation_id, operation, args_json, title, run_at, status, detail, created_by, created_at, updated_at)
		 VALUES ('chat','reminder','{"text":"legacy"}','Legacy','2030-01-01T12:00:00Z','pending','','user','now','now')`,
		`PRAGMA user_version=56`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var runAt, local, zone, args string
		if err := db.QueryRowContext(ctx, `SELECT run_at, local_time, time_zone, args_json FROM timers WHERE title='Legacy'`).
			Scan(&runAt, &local, &zone, &args); err != nil {
			t.Fatal(err)
		}
		if runAt != "2030-01-01T12:00:00Z" || local != "" || zone != "" || args != `{"text":"legacy"}` {
			t.Fatalf("legacy timer changed: %q %q %q %q", runAt, local, zone, args)
		}
		var version int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
			t.Fatalf("version = %d, %v", version, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestV57FailureRollsBack leaves the previous version and schema untouched
// when an incomplete set of timer columns is found.
func TestV57FailureRollsBack(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `ALTER TABLE timers DROP COLUMN local_time`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version=56`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err == nil {
		t.Fatal("expected conflicting time_zone column to abort migration")
	}
	var version, count int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 56 {
		t.Fatalf("version after rollback = %d, %v", version, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('timers') WHERE name='local_time'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("first column survived rollback = %d, %v", count, err)
	}
}
