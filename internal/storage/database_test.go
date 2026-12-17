// Tests for SQLite schema migration and connection settings.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigrationKeepsVersionOneResults verifies existing text and its index survive.
func TestMigrationKeepsVersionOneResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := old.Exec(resultsSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO results VALUES
		('result', 'task', 'tool', '2026-01-01T00:00:00Z', 11, 1, 0, 0);
		INSERT INTO result_chunks(result_id, number, content) VALUES ('result', 1, 'hello world');
		PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var content string
	if err := db.QueryRow(`SELECT c.text FROM content_chunks_fts f
		JOIN content_chunks c ON c.id = f.rowid WHERE content_chunks_fts MATCH 'hello'`).Scan(&content); err != nil || content != "hello world" {
		t.Fatalf("migrated search: %q, %v", content, err)
	}
	if _, err := db.Exec(`DELETE FROM results WHERE id = 'result'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM content_items`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("content left after result delete: %d, %v", left, err)
	}
	var version, foreignKeys int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version: %d, %v", version, err)
	}
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign keys: %d, %v", foreignKeys, err)
	}
	if _, err := db.Exec("INSERT INTO worker_events(worker_id, created_at, status, detail) VALUES ('missing', '', '', '')"); err == nil {
		t.Fatal("foreign key violation was accepted")
	}
}

// TestSpecialPath opens filenames containing URI punctuation without changing them.
func TestSpecialPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results ? test.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO results VALUES ('id', 'task', '', '', 0, 0, 0, 0)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var count int
	if err := db.QueryRow("SELECT count(*) FROM results").Scan(&count); err != nil || count != 1 {
		t.Fatalf("reopened database: %d, %v", count, err)
	}
}
