// This test checks the version 54 migration: memory tables exist with their
// defaults, bounds are enforced by the schema, and old versions are removed
// with their memory.
package storage_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/storage"
)

// TestMemoryMigration checks defaults, constraints and cascade.
func TestMemoryMigration(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var enabled, suggestions int
	if err := db.QueryRowContext(ctx, `SELECT enabled, suggestions FROM memory_settings WHERE id = 1`).Scan(&enabled, &suggestions); err != nil || enabled != 1 || suggestions != 3 {
		t.Fatalf("defaults: %d %d %v", enabled, suggestions, err)
	}
	insert := `INSERT INTO memories(title, description, origin, status, created_at, updated_at) VALUES (?, 'd', 'owner', 'active', 't', 't')`
	if _, err := db.ExecContext(ctx, insert, strings.Repeat("a", 121)); err == nil {
		t.Fatal("a long title must be refused")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO memories(title, description, origin, status, weight, created_at, updated_at) VALUES ('t', 'd', 'owner', 'active', 3, 't', 't')`); err == nil {
		t.Fatal("weight out of range must be refused")
	}
	res, err := db.ExecContext(ctx, insert, "ok")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO memory_versions(memory_id, title, event, description, recall_when, changed_at) VALUES (?, 'a', '', 'b', '', 't')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memory_versions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("versions must cascade: %d %v", n, err)
	}
}
