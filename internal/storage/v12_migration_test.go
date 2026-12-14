// This test verifies upgrading from version 11 to version 12 (the worker
// model extras table for one-shot mode and agent usage notes).
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestVersionTwelveMigration upgrades a v11 database and checks the new table
// accepts both modes and rejects an unknown one.
func TestVersionTwelveMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v12.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a v11 database: no extras table.
	if _, err := db.Exec(`DROP TABLE worker_model_extras; PRAGMA user_version = 11`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	up, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v11 -> v12 failed: %v", err)
	}
	defer up.Close()
	if _, err := up.Exec(`INSERT INTO worker_model_extras(name, mode, notes) VALUES ('a', 'one-shot', 'n')`); err != nil {
		t.Fatalf("extras table missing: %v", err)
	}
	if _, err := up.Exec(`INSERT INTO worker_model_extras(name, mode) VALUES ('b', 'bogus')`); err == nil {
		t.Fatal("an unknown mode must be rejected")
	}
	var version int
	if err := up.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("got version %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
}
