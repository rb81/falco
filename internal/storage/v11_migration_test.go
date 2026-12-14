// These tests verify upgrading from version 10 to version 11 (conversation
// titles and the agent profile table).
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestVersionElevenMigration upgrades a v10 database and keeps existing rows.
func TestVersionElevenMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v11.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a v10 database: no title column, no profile table.
	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('old', 'now');
		ALTER TABLE conversations DROP COLUMN title;
		DROP TABLE agent_profile;
		PRAGMA user_version = 10`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	up, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v10 -> v11 failed: %v", err)
	}
	defer up.Close()
	var title string
	if err := up.QueryRow(`SELECT title FROM conversations WHERE id = 'old'`).Scan(&title); err != nil || title != "" {
		t.Fatalf("title column missing or not empty: %q %v", title, err)
	}
	if _, err := up.Exec(`INSERT INTO agent_profile(id, name, description) VALUES (1, 'a', 'b')`); err != nil {
		t.Fatalf("agent_profile missing: %v", err)
	}
	var version int
	if err := up.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("got version %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
}
