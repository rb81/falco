// These tests cover the version 90 Mailbox columns: a fresh database carries
// archived_at and deleted_at on channel_messages with their partial indexes,
// a database made at version 89 gains the columns without losing its
// messages, and a rewound database that already has them upgrades cleanly.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// assertV90Schema checks the Mailbox columns and their partial indexes exist.
func assertV90Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, col := range []string{"archived_at", "deleted_at"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('channel_messages') WHERE name = ?`, col).Scan(&n); err != nil || n != 1 {
			t.Errorf("column %s: count = %d (%v), want 1", col, n, err)
		}
	}
	for _, idx := range []string{"channel_messages_archived", "channel_messages_trashed"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s: count = %d (%v), want 1", idx, n, err)
		}
	}
}

// TestV90FreshDatabase checks a fresh database opens at version 90 with the
// Mailbox columns, and that a message row can carry both timestamps.
func TestV90FreshDatabase(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	assertV90Schema(t, db)
	if _, err := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body,
		attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at, archived_at, deleted_at)
		VALUES ('p', 'i', 'in', 'received', '[]', 's', 'b', '[]', '', '', 'k90', '', 'now', 'now', 'later', 'gone')`); err != nil {
		t.Fatalf("insert with both timestamps: %v", err)
	}
	var archived, deleted sql.NullString
	if err := db.QueryRow(`SELECT archived_at, deleted_at FROM channel_messages WHERE idempotency_key = 'k90'`).Scan(&archived, &deleted); err != nil ||
		archived.String != "later" || deleted.String != "gone" {
		t.Errorf("timestamps = %v, %v (%v)", archived, deleted, err)
	}
}

// TestV90UpgradeFrom89 checks a version 89 database gains the columns while
// its messages keep their rows and stay unfiled and untrashed.
func TestV90UpgradeFrom89(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body,
			attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at)
			VALUES ('p', 'i', 'in', 'received', '[]', 'keep me', 'b', '[]', '', '', 'k89', '', 'now', 'now')`,
		`DROP INDEX IF EXISTS channel_messages_archived`,
		`DROP INDEX IF EXISTS channel_messages_trashed`,
		`ALTER TABLE channel_messages DROP COLUMN archived_at`,
		`ALTER TABLE channel_messages DROP COLUMN deleted_at`,
		`PRAGMA user_version = 89`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	assertV90Schema(t, db)
	var subject string
	var archived, deleted sql.NullString
	if err := db.QueryRow(`SELECT subject, archived_at, deleted_at FROM channel_messages WHERE idempotency_key = 'k89'`).
		Scan(&subject, &archived, &deleted); err != nil || subject != "keep me" || archived.Valid || deleted.Valid {
		t.Errorf("message row = %q, archived %v, deleted %v (%v)", subject, archived, deleted, err)
	}
}

// TestV90RewindIdempotent checks a database rewound to version 89 that already
// carries the columns and indexes upgrades cleanly and keeps exactly one of
// each index.
func TestV90RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 89`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	assertV90Schema(t, db)
	for _, idx := range []string{"channel_messages_archived", "channel_messages_trashed"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s after rewind: count = %d (%v), want exactly 1", idx, n, err)
		}
	}
}
