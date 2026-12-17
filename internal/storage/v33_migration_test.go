// This file tests the version 33 step that moves result text onto the content
// store: chunk numbers and text must survive, and the old tables must go.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestUpgradeToV33KeepsResultChunks upgrades a database holding two results and
// checks the chunks are copied one for one with the same numbers.
func TestUpgradeToV33KeepsResultChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v33.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO results VALUES
		('a', 'task', 'tool', '2026-01-01T00:00:00Z', 15, 3, 0, 0),
		('b', 'task', 'tool', '2026-01-01T00:00:00Z', 5, 1, 0, 0);
		INSERT INTO result_chunks(result_id, number, content) VALUES
		('a', 1, 'alpha '), ('a', 2, 'beta '), ('a', 3, 'gamma'), ('b', 1, 'delta');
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
	var joined string
	if err := db.QueryRow(`SELECT group_concat(c.text, '') FROM (
		SELECT c.text FROM content_chunks c JOIN content_items i ON i.id = c.item_id
		WHERE i.kind = 'result' AND i.ref = 'a' ORDER BY c.number) c`).Scan(&joined); err != nil || joined != "alpha beta gamma" {
		t.Fatalf("copied chunks: %q, %v", joined, err)
	}
	var pending, tables int
	if err := db.QueryRow(`SELECT count(*) FROM content_chunks WHERE embed_state = 'pending'`).Scan(&pending); err != nil || pending != 4 {
		t.Fatalf("pending chunks: %d, %v", pending, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'result_chunks'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("old table left: %d, %v", tables, err)
	}
}

// TestUpgradeToV35RaisesOldThreadDefault checks a database still on the old
// default of 2 threads moves to 4, while a custom value is kept.
func TestUpgradeToV35RaisesOldThreadDefault(t *testing.T) {
	for _, tc := range []struct{ before, want int }{{2, 4}, {3, 3}} {
		path := filepath.Join(t.TempDir(), "v35.db")
		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE embed_settings SET threads = ?; PRAGMA user_version = 34`, tc.before); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		db, err = Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := db.QueryRow(`SELECT threads FROM embed_settings`).Scan(&got); err != nil || got != tc.want {
			t.Fatalf("before %d: got %d, want %d (%v)", tc.before, got, tc.want, err)
		}
		_ = db.Close()
	}
}
