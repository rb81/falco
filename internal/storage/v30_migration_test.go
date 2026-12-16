// This test covers the version 30 migration: upgrading a version 29 database
// adds the reply and event columns, keeps existing rows and can run twice.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestUpgradeToV30 removes the new columns from a fresh database, then opens
// it again so the real migration runs.
func TestUpgradeToV30(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`ALTER TABLE channel_messages DROP COLUMN reply_to`,
		`ALTER TABLE inbox_messages DROP COLUMN event`,
		`INSERT INTO conversations(id, created_at) VALUES ('c', 'x')`,
		`INSERT INTO inbox_messages(conversation_id, content, created_at) VALUES ('c', 'old', 'x')`,
		`PRAGMA user_version = 29`,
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
		var event int
		if err := db.QueryRow(`SELECT event FROM inbox_messages WHERE content = 'old'`).Scan(&event); err != nil || event != 0 {
			t.Fatalf("event column: %d %v", event, err)
		}
		if _, err := db.Exec(`SELECT reply_to FROM channel_messages`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO inbox_messages(conversation_id, content, created_at, event) VALUES ('c', 'bad', 'x', 2)`); err == nil {
			t.Fatal("event accepts a value other than 0 and 1")
		}
		db.Close()
	}
}
