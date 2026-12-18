// This file tests the version 43 step that lets a Library file belong to
// several workspaces: existing single tags must be kept as rows, global files
// must stay without rows, and the tag table must follow file and workspace
// deletion.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpgradeToV43MovesLibraryTags upgrades a version 42 database that holds
// a global file, a tagged file and a file tagged with a workspace that no
// longer exists, and checks nothing is lost.
func TestUpgradeToV43MovesLibraryTags(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v43.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE library_file_workspaces`,
		// Put the version 42 column back so the old shape can be loaded.
		`ALTER TABLE library_files ADD COLUMN workspace_id TEXT CHECK(workspace_id IS NULL OR length(CAST(workspace_id AS BLOB)) BETWEEN 1 AND 128)`,
		`CREATE INDEX library_files_workspace ON library_files(workspace_id)`,
		`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w1', 'Work', 'work', 'now', 'now')`,
		`PRAGMA foreign_keys = OFF`,
		`INSERT INTO library_files(id, name, size, hash, workspace_id, status, data, created_at, updated_at) VALUES
		 ('file-glob', 'g', 1, '` + strings.Repeat("a", 64) + `', NULL, 'ready', x'00', 'now', 'now'),
		 ('file-work', 'w', 1, '` + strings.Repeat("b", 64) + `', 'w1', 'ready', x'00', 'now', 'now'),
		 ('file-gone', 'x', 1, '` + strings.Repeat("c", 64) + `', 'missing', 'ready', x'00', 'now', 'now')`,
		`INSERT INTO content_items(kind, ref, workspace, title, bytes, chunk_count, truncated, created_at) VALUES
		 ('library', 'file-work', 'w1', 'w', 1, 0, 0, 'now'), ('result', 'r1', 'w1', 'r', 1, 0, 0, 'now')`,
		`PRAGMA foreign_keys = ON`,
		`PRAGMA user_version = 42`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = db.Close()
	if db, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rows := func(q string) string {
		var out string
		if err := db.QueryRow(q).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := rows(`SELECT ifnull(group_concat(file_id || ':' || workspace_id), '') FROM library_file_workspaces`); got != "file-work:w1" {
		t.Fatalf("tag rows = %q", got)
	}
	if got := rows(`SELECT count(*) FROM library_files`); got != "3" {
		t.Fatalf("files kept = %s", got)
	}
	if got := rows(`SELECT count(*) FROM pragma_table_info('library_files') WHERE name = 'workspace_id'`); got != "0" {
		t.Fatalf("old column still present: %s", got)
	}
	if got := rows(`SELECT workspace FROM content_items WHERE kind = 'library'`); got != "" {
		t.Fatalf("library text still tagged %q", got)
	}
	if got := rows(`SELECT workspace FROM content_items WHERE kind = 'result'`); got != "w1" {
		t.Fatalf("other kinds must keep their workspace, got %q", got)
	}
	// Tag rows follow file and workspace deletion.
	if _, err := db.Exec(`INSERT INTO library_file_workspaces(file_id, workspace_id) VALUES ('file-glob', 'w1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM library_files WHERE id = 'file-glob'`); err != nil {
		t.Fatal(err)
	}
	if got := rows(`SELECT count(*) FROM library_file_workspaces`); got != "1" {
		t.Fatalf("rows after file delete = %s", got)
	}
	if _, err := db.Exec(`DELETE FROM workspaces WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	if got := rows(`SELECT count(*) FROM library_file_workspaces`); got != "0" {
		t.Fatalf("rows after workspace delete = %s", got)
	}
}
