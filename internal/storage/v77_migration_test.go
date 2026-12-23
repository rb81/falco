// These tests cover the version 77 To-do recurrence and reminder columns:
// upgrading a v76 database keeps every task and adds the new columns with
// their defaults, and reopening is stable.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV77TodosRecurringColumns checks the upgrade, the defaults and a reopen.
func TestV77TodosRecurringColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Rewind to v76 with one task, then upgrade by reopening.
	for _, stmt := range []string{
		`INSERT INTO todo_groups(id, name, description, sort_order, archived, created_at, updated_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'G', '', 1, 0, 't', 't')`,
		`INSERT INTO todo_tasks(id, group_id, title, description, owner, status, priority, due_at, due_zone, sort_order, archived, completed_at, cancelled_at, created_at, updated_at)
		 VALUES ('bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'Task', '', '', 'open', 'normal', '2030-01-01T12:00:00Z', 'UTC', 1, 0, '', '', 't', 't')`,
		`PRAGMA user_version = 76`,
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
		var rec string
		var remind, sent int
		if err := db.QueryRowContext(ctx, `SELECT recurrence, remind_before, reminder_sent FROM todo_tasks WHERE id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`).
			Scan(&rec, &remind, &sent); err != nil {
			t.Fatal(err)
		}
		if rec != "" || remind != 0 || sent != 0 {
			t.Fatalf("defaults changed: recurrence=%q remind_before=%d reminder_sent=%d", rec, remind, sent)
		}
		// The schema checks the new columns like the old ones.
		if _, err := db.ExecContext(ctx, `UPDATE todo_tasks SET recurrence = 'hourly' WHERE id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`); err == nil {
			t.Fatal("bogus recurrence must be rejected by the schema")
		}
		if _, err := db.ExecContext(ctx, `UPDATE todo_tasks SET remind_before = -1 WHERE id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`); err == nil {
			t.Fatal("negative remind_before must be rejected by the schema")
		}
		var version int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if version != CurrentSchemaVersion {
			t.Fatalf("user_version = %d, want %d", version, CurrentSchemaVersion)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
