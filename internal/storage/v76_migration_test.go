// Test for the v76 migration: To-do tables.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV76TodoTables checks the To-do tables exist with their constraints and
// foreign keys, and that a fresh database opens at the current version.
func TestV76TodoTables(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("user_version = %d, %v", version, err)
	}
	// A task needs a known group; a dependency needs known tasks; a self-link
	// and an unknown status are refused by the schema.
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, sort_order, created_at, updated_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'nope', 'x', 1, 't', 't')`); err == nil {
		t.Fatal("task accepted an unknown group")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_groups(id, name, sort_order, created_at, updated_at) VALUES ('bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'g', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, status, sort_order, created_at, updated_at) VALUES ('cccccccccccccccccccccccccccccccc', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'x', 'open', 1, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, status, sort_order, created_at, updated_at) VALUES ('eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'x', 'bogus', 2, 't', 't')`); err == nil {
		t.Fatal("task accepted an unknown status")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, sort_order, created_at, updated_at) VALUES ('dddddddddddddddddddddddddddddddd', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'y', 2, 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES ('cccccccccccccccccccccccccccccccc', 'cccccccccccccccccccccccccccccccc')`); err == nil {
		t.Fatal("self-dependency accepted")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES ('cccccccccccccccccccccccccccccccc', 'nope')`); err == nil {
		t.Fatal("dependency on an unknown task accepted")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES ('cccccccccccccccccccccccccccccccc', 'dddddddddddddddddddddddddddddddd')`); err != nil {
		t.Fatal(err)
	}
	// Deleting a group removes its tasks and their dependencies with it.
	if _, err := db.ExecContext(ctx, `DELETE FROM todo_groups WHERE id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'`); err != nil {
		t.Fatal(err)
	}
	var tasks, deps int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM todo_tasks`).Scan(&tasks); err != nil || tasks != 0 {
		t.Fatalf("tasks after group delete: %d %v", tasks, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM todo_task_deps`).Scan(&deps); err != nil || deps != 0 {
		t.Fatalf("deps after group delete: %d %v", deps, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopening keeps the current version and runs the migrations idempotently.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("user_version after reopen = %d, %v", version, err)
	}
}
