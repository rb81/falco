// These tests cover the version 87 origin chat reference: a fresh database has
// the origin_chat_id column on conversations, a database made at version 86
// gains it without losing its chats, a chat that names its origin keeps the
// reference, deleting the origin chat clears it, and a rewound database that
// already has the column upgrades cleanly.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestV87AddsOriginChatID checks a fresh database carries the column and that
// the origin reference behaves like a foreign key that clears on delete.
func TestV87AddsOriginChatID(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertV87Schema(t, db)
	for _, stmt := range []string{
		`INSERT INTO conversations(id, created_at) VALUES ('origin', 'now')`,
		`INSERT INTO conversations(id, created_at, origin_chat_id) VALUES ('user', 'now', 'origin')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	var origin sql.NullString
	if err := db.QueryRow(`SELECT origin_chat_id FROM conversations WHERE id = 'user'`).Scan(&origin); err != nil || origin.String != "origin" {
		t.Errorf("origin_chat_id = %v (%v)", origin, err)
	}
	// Deleting the origin chat clears the reference instead of dangling.
	if _, err := db.Exec(`DELETE FROM conversations WHERE id = 'origin'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT origin_chat_id FROM conversations WHERE id = 'user'`).Scan(&origin); err != nil || origin.Valid {
		t.Errorf("origin_chat_id after delete = %v (%v)", origin, err)
	}
}

// TestV87UpgradeFrom86 checks a version 86 database gains the column while its
// chats keep their rows and stay without an origin.
func TestV87UpgradeFrom86(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO conversations(id, created_at, title) VALUES ('c', 'now', 'keep me')`,
		`ALTER TABLE conversations DROP COLUMN origin_chat_id`,
		`PRAGMA user_version = 86`,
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
	assertV87Schema(t, db)
	var title string
	var origin sql.NullString
	if err := db.QueryRow(`SELECT title, origin_chat_id FROM conversations WHERE id = 'c'`).Scan(&title, &origin); err != nil || title != "keep me" || origin.Valid {
		t.Errorf("chat row = %q, origin %v (%v)", title, origin, err)
	}
}

// TestV87RewindIdempotent checks a database rewound to version 86 that already
// has the origin_chat_id column upgrades cleanly.
func TestV87RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 86`); err != nil {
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
	assertV87Schema(t, db)
}

// assertV87Schema checks the origin_chat_id column is present on conversations.
func assertV87Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('conversations') WHERE name='origin_chat_id'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("origin_chat_id column count = %d (%v)", n, err)
	}
}
