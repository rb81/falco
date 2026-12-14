// This test verifies upgrading from version 12 to version 13 (the structured
// output setting on worker model extras).
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestVersionThirteenMigration upgrades a v12 database and checks existing
// rows default to "auto" and unknown settings are rejected.
func TestVersionThirteenMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v13.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a v12 database: the extras table without the new column.
	if _, err := db.Exec(`DROP TABLE worker_model_extras;
		CREATE TABLE worker_model_extras (name TEXT PRIMARY KEY, mode TEXT NOT NULL DEFAULT 'agent' CHECK(mode IN ('agent', 'one-shot')), notes TEXT NOT NULL DEFAULT '');
		INSERT INTO worker_model_extras(name, mode, notes) VALUES ('old', 'agent', '');
		PRAGMA user_version = 12`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	up, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v12 -> v13 failed: %v", err)
	}
	defer up.Close()
	var got string
	if err := up.QueryRow(`SELECT structured FROM worker_model_extras WHERE name = 'old'`).Scan(&got); err != nil || got != "auto" {
		t.Fatalf("existing row: %q %v", got, err)
	}
	if _, err := up.Exec(`INSERT INTO worker_model_extras(name, structured) VALUES ('x', 'bogus')`); err == nil {
		t.Fatal("an unknown structured setting must be rejected")
	}
}
