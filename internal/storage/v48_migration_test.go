// This file verifies the version 48 workspace Library context schema step.
package storage

import (
	"context"
	"strings"
	"testing"
)

// TestV48AddsReferenceModeToExistingLinks keeps every old link in reference mode.
func TestV48AddsReferenceModeToExistingLinks(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, t.TempDir()+"/v48.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var has int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('library_file_workspaces')
		WHERE name = 'context_mode'`).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has == 0 {
		if _, err := db.ExecContext(ctx, `ALTER TABLE library_file_workspaces
			ADD COLUMN context_mode TEXT NOT NULL DEFAULT 'reference'
			CHECK(context_mode IN ('reference', 'full_text'))`); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w1', 'One', 'one', 'now', 'now')`,
		`INSERT INTO library_files(id, name, size, hash, status, data, created_at, updated_at)
		 VALUES ('file-v48-1', 'one.txt', 1, '` + strings.Repeat("a", 64) + `', 'ready', x'61', 'now', 'now')`,
		`INSERT INTO library_file_workspaces(file_id, workspace_id) VALUES ('file-v48-1', 'w1')`,
		`ALTER TABLE library_file_workspaces DROP COLUMN context_mode`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateV48(ctx, tx, 47); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, `SELECT context_mode FROM library_file_workspaces
		WHERE file_id = 'file-v48-1' AND workspace_id = 'w1'`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "reference" {
		t.Fatalf("existing link mode = %q", mode)
	}
	if _, err := db.ExecContext(ctx, `UPDATE library_file_workspaces SET context_mode = 'other'
		WHERE file_id = 'file-v48-1' AND workspace_id = 'w1'`); err == nil {
		t.Fatal("invalid context mode was accepted")
	}
}
