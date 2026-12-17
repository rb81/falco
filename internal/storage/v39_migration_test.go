// This file tests the version 39 step that adds the agent thoughts tables.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestUpgradeToV39AddsThoughtTables upgrades a version 38 database and checks
// the thoughts table, its size limit and the default-off setting row.
func TestUpgradeToV39AddsThoughtTables(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v39.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE agent_thoughts; DROP TABLE thought_prefs; PRAGMA user_version = 38`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version, show int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version %d, %v", version, err)
	}
	if err := db.QueryRow(`SELECT show_thoughts FROM thought_prefs WHERE id = 1`).Scan(&show); err != nil || show != 0 {
		t.Fatalf("setting row: %d, %v", show, err)
	}
	if _, err := db.Exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES ('c', 1, 'ok', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES ('c', 1, ?, 'now')`, string(make([]byte, 16385))); err == nil {
		t.Fatal("oversized thought accepted")
	}
}
