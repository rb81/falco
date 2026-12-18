// This file checks original storage upgrades without changing legacy attachments.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestV49PreservesHistoricalAttachments verifies upgrade, reopen and cascade.
func TestV49PreservesHistoricalAttachments(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "files.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE attachment_originals`,
		`INSERT INTO attachments(id, conversation_id, name, kind, mime, size, sha256, data, created_at)
		 VALUES ('old', 'c1', 'old.png', 'image', 'image/png', 1, '` + strings.Repeat("a", 64) + `', x'01', 'now')`,
		`PRAGMA user_version = 48`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM attachments WHERE id = 'old' AND data = x'01'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("historical copy: %d %v", count, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM attachment_originals`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("historical originals: %d %v", count, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO attachment_originals(attachment_id, mime, data) VALUES ('old', 'image/png', x'01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM attachments WHERE id = 'old'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM attachment_originals`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cascade: %d %v", count, err)
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("reopen schema validation: %v", err)
	}
}
