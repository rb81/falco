// These tests cover the version 23 migration that adds workspaces: upgrading a
// version 22 database with existing conversations, the schema rules, and
// rollback when the migration cannot finish.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// downgradeToV22 removes the workspace schema from a fresh database and adds
// one conversation, so the next Open performs the real migration.
func downgradeToV22(t *testing.T, path string, extra ...string) {
	t.Helper()
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`DROP INDEX conversations_workspace`,
		`ALTER TABLE conversations DROP COLUMN workspace_id`,
		`DROP TABLE workspaces`,
		`INSERT INTO conversations(id, created_at) VALUES ('existing', 'date')`,
	}
	for _, stmt := range append(stmts, extra...) {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 22`); err != nil {
		t.Fatal(err)
	}
}

// TestUpgradeToV23 keeps existing conversations (with no workspace) and
// enforces the workspace rules: unique names ignoring case, limits, and
// conversations moving to none when their workspace is deleted.
func TestUpgradeToV23(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	downgradeToV22(t, path)
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v22 -> v23: %v", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version %d, %v", version, err)
	}
	var ws any = "unset"
	if err := db.QueryRow(`SELECT workspace_id FROM conversations WHERE id = 'existing'`).Scan(&ws); err != nil || ws != nil {
		t.Fatalf("existing conversation workspace: %v, %v", ws, err)
	}
	if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w1', 'Home', 'home', 'd', 'd')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w2', 'HOME', 'home', 'd', 'd')`); err == nil {
		t.Fatal("a duplicate name key must be rejected")
	}
	if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at) VALUES ('w3', 'Big', 'big', ?, 'd', 'd')`, string(make([]byte, 16385))); err == nil {
		t.Fatal("oversized instructions must be rejected")
	}
	if _, err := db.Exec(`UPDATE conversations SET workspace_id = 'missing' WHERE id = 'existing'`); err == nil {
		t.Fatal("a conversation cannot join an unknown workspace")
	}
	if _, err := db.Exec(`UPDATE conversations SET workspace_id = 'w1' WHERE id = 'existing'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM workspaces WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM conversations WHERE id = 'existing' AND workspace_id IS NULL`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("conversation must survive with no workspace: %d, %v", count, err)
	}
}

// TestV23MigrationRollback leaves a version 22 database unchanged when the
// workspaces name is already taken by an index.
func TestV23MigrationRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	downgradeToV22(t, path, `CREATE INDEX workspaces ON conversations(created_at)`)
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("expected the migration to fail")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version, columns int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 22 {
		t.Fatalf("version after failure: %d, %v", version, err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM pragma_table_info('conversations') WHERE name = 'workspace_id'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("column left behind: %d, %v", columns, err)
	}
}
