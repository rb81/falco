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

// TestUpgradeToV31 removes the sender checks column, then opens the database
// again so the real migration adds it back with an empty value for old rows.
func TestUpgradeToV31(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`ALTER TABLE channel_messages DROP COLUMN auth`,
		`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, created_at, updated_at)
		 VALUES ('p', 'i', 'in', 'received', '[]', 's', 'b', '[]', '', '', 'k', '', '', '', 0, 'x', 'x')`,
		`PRAGMA user_version = 30`,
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
		var auth string
		if err := db.QueryRow(`SELECT auth FROM channel_messages WHERE idempotency_key = 'k'`).Scan(&auth); err != nil || auth != "" {
			t.Fatalf("auth column: %q %v", auth, err)
		}
		db.Close()
	}
}
