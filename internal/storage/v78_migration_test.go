// These tests cover the version 78 calendar creation record: upgrading a v77
// database adds the table, the foreign key ties it to its calendar instance,
// and reopening is stable.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV78CalendarCreatedEvents checks the upgrade, the foreign key and a reopen.
func TestV78CalendarCreatedEvents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Rewind to v77, then upgrade by reopening.
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 77`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
			t.Fatalf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
		}
		// A mark for an unknown instance is refused by the foreign key.
		if _, err := db.ExecContext(ctx, `INSERT INTO calendar_created_events(instance_id, event_id, created_at) VALUES ('nope', '/cal/work/a.ics', 't')`); err == nil {
			t.Fatal("mark for an unknown instance must be rejected by the schema")
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
