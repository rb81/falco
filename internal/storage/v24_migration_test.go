// These tests cover the version 24 migration that adds artifacts: upgrading a
// version 23 database, the schema rules (allow-list, size match, cascade) and
// rejection of a changed table on a later open.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// downgradeToV23 removes the artifacts schema from a fresh database so the
// next Open performs the real migration.
func downgradeToV23(t *testing.T, path string) {
	t.Helper()
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{`DROP TABLE artifacts`, `PRAGMA user_version = 23`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// TestUpgradeToV24 creates the table and enforces its rules.
func TestUpgradeToV24(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	downgradeToV23(t, path)
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v23 -> v24: %v", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version %d, %v", version, err)
	}
	for _, stmt := range []string{
		`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated) VALUES ('r1', 'w1', '', 'd', 0, 0, 0, 0)`,
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at) VALUES ('w1', 'g', 'i', 'm', '[]', 1, 1, 'completed', 'd', 'd')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	insert := func(id, kind, mime string, size int, data []byte) error {
		_, err := db.Exec(`INSERT INTO artifacts(id, worker_id, result_id, kind, mime, size, sha256, data, created_at)
			VALUES (?, 'w1', 'r1', ?, ?, ?, ?, ?, 'd')`, id, kind, mime, size, strings.Repeat("a", 64), data)
		return err
	}
	if err := insert("a1", "image", "image/png", 3, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"svg":           insert("a2", "image", "image/svg+xml", 3, []byte{1, 2, 3}),
		"html":          insert("a3", "image", "text/html", 3, []byte{1, 2, 3}),
		"unknown kind":  insert("a4", "video", "image/png", 3, []byte{1, 2, 3}),
		"size mismatch": insert("a5", "image", "image/png", 4, []byte{1, 2, 3}),
		"empty":         insert("a6", "image", "image/png", 0, []byte{}),
		"text body":     insert("a7", "image", "image/png", 3, nil),
	} {
		if err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	if _, err := db.Exec(`INSERT INTO artifacts(id, worker_id, result_id, kind, mime, size, sha256, data, created_at)
		VALUES ('a8', 'nobody', 'r1', 'image', 'image/png', 1, ?, x'01', 'd')`, strings.Repeat("a", 64)); err == nil {
		t.Error("an unknown worker must be rejected")
	}
	if _, err := db.Exec(`DELETE FROM results WHERE id = 'r1'`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM artifacts`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("artifacts must go with their result: %d, %v", count, err)
	}
}

// TestV24ReopenAndChangedTable keeps a current database working and refuses
// one whose artifacts table was weakened.
func TestV24ReopenAndChangedTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE artifacts`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE artifacts (id TEXT PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("a weakened artifacts table must be refused")
	}
}
