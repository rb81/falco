// Test for the v72 migration: Library authorship and the deletion request queue.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestV72UpgradeMarksExistingFilesAsUsers upgrades a version 71 database that
// holds a Library file: the file becomes the user's and the queue exists.
func TestV72UpgradeMarksExistingFilesAsUsers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE library_delete_requests`,
		`ALTER TABLE library_files DROP COLUMN author`,
		`INSERT INTO library_files(id, name, size, hash, status, data, created_at, updated_at) VALUES ('file-0001', 'old.txt', 1, '` + strings.Repeat("a", 64) + `', 'ready', x'41', 'now', 'now')`,
		`PRAGMA user_version = 71`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer db.Close()
	var author string
	if err := db.QueryRowContext(ctx, `SELECT author FROM library_files WHERE id = 'file-0001'`).Scan(&author); err != nil || author != "user" {
		t.Fatalf("author = %q, %v", author, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO library_delete_requests(file_id, file_name, status, created_at) VALUES ('file-0001', 'old.txt', 'pending', 'now')`); err != nil {
		t.Fatalf("queue table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE library_files SET author = 'bot' WHERE id = 'file-0001'`); err == nil {
		t.Fatal("author accepted a value other than user or agent")
	}
}
