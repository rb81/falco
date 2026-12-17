// This test covers the version 32 migration: upgrading a version 31 database
// adds the content tables, keeps existing data and can run twice. It also
// checks that deleting an item removes its chunks and search entries.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestUpgradeToV32 drops the content tables from a fresh database, resets the
// version, then opens it again so the real migration runs.
func TestUpgradeToV32(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE content_chunks_fts`, `DROP TABLE content_chunks`, `DROP TABLE content_items`,
		`INSERT INTO conversations(id, created_at) VALUES ('c', 'x')`,
		`PRAGMA user_version = 31`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()
	for i := 0; i < 2; i++ {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("existing data: %d %v", n, err)
		}
		for _, stmt := range []string{
			`INSERT INTO content_items(id, kind, ref, bytes, chunk_count, truncated, created_at) VALUES (1, 'result', 'r', 4, 1, 0, 'x')`,
			`INSERT INTO content_chunks(item_id, number, text, hash) VALUES (1, 1, 'text', '0000000000000000000000000000000000000000000000000000000000000000')`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		if err := db.QueryRow(`SELECT count(*) FROM content_chunks_fts WHERE content_chunks_fts MATCH 'text'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("search entry: %d %v", n, err)
		}
		if _, err := db.Exec(`DELETE FROM content_items WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM content_chunks_fts WHERE content_chunks_fts MATCH 'text'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("search entry left after delete: %d %v", n, err)
		}
		db.Close()
	}
}
