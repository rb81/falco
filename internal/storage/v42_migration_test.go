// This file tests the version 42 step that adds the Library file table.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpgradeToV42AddsLibraryTable upgrades a version 41 database and checks
// that the same bytes cannot be stored twice and that bad statuses are refused.
func TestUpgradeToV42AddsLibraryTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v42.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE library_files; PRAGMA user_version = 41`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if db, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	insert := func(id, hash, status string) error {
		_, err := db.Exec(`INSERT INTO library_files(id, name, size, hash, status, data, created_at, updated_at) VALUES (?, 'n', 1, ?, ?, x'00', 'now', 'now')`,
			id, strings.Repeat(hash, 64), status)
		return err
	}
	if err := insert("file-0001", "a", "queued"); err != nil {
		t.Fatal(err)
	}
	if insert("file-0002", "a", "queued") == nil {
		t.Fatal("duplicate hash accepted")
	}
	if insert("file-0003", "b", "bogus") == nil {
		t.Fatal("unknown status accepted")
	}
}
