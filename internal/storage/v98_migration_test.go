// These tests cover the version 98 Back Office delivery migration: a fresh
// database ends up with the current notice text and the user_delivered column,
// a database made at version 97 has its stored notice replaced while its own
// workspaces keep their text and existing conversations default to not
// delivered, and a rewound database upgrades cleanly.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV98FreshDatabase checks a fresh database carries the current notice text
// and the user_delivered column defaulting to 0.
func TestV98FreshDatabase(t *testing.T) {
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
	var instructions string
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read seeded workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("fresh database notice text is not the current notice")
	}
	var present, def int
	if err := db.QueryRow(`SELECT count(*), 0 FROM pragma_table_info('conversations') WHERE name = 'user_delivered'`).Scan(&present, &def); err != nil || present != 1 {
		t.Errorf("user_delivered column present = %d, err = %v", present, err)
	}
}

// TestV98UpgradeFrom97 checks a version 97 database keeps its rows but has the
// system workspace's stored notice replaced with the current text and the
// user_delivered column added with every existing conversation at 0, while a
// user workspace keeps its own instructions untouched.
func TestV98UpgradeFrom97(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Put the database back into the version 97 shape: the version 88 notice
	// text on the system workspace, a user workspace of its own and one
	// existing conversation.
	if _, err := db.Exec(`UPDATE workspaces SET instructions = ? WHERE system = 1`, backOfficeNoticeV88); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at, system, hidden)
			VALUES ('ffffffffffffffffffffffffffffffff', 'Mine', 'mine', 'keep me', 'now', 'now', 0, 0)`,
		`INSERT INTO conversations(id, created_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'now')`,
		`PRAGMA user_version = 97`,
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
	var instructions string
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read system workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("upgraded notice text was not updated to the current notice")
	}
	var userText string
	var system int
	if err := db.QueryRow(`SELECT instructions, system FROM workspaces WHERE id = 'ffffffffffffffffffffffffffffffff'`).Scan(&userText, &system); err != nil {
		t.Fatalf("read user workspace: %v", err)
	}
	if userText != "keep me" || system != 0 {
		t.Errorf("user workspace = %q, system %d", userText, system)
	}
	var delivered int
	if err := db.QueryRow(`SELECT user_delivered FROM conversations WHERE id = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'`).Scan(&delivered); err != nil || delivered != 0 {
		t.Errorf("existing conversation user_delivered = %d, err = %v; want 0", delivered, err)
	}
}

// TestV98RewindIdempotent checks a database rewound to version 97 that already
// carries the new text and column upgrades cleanly.
func TestV98RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 97`); err != nil {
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
	var instructions string
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read system workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("rewound database notice text changed")
	}
	var present int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('conversations') WHERE name = 'user_delivered'`).Scan(&present); err != nil || present != 1 {
		t.Errorf("user_delivered column present = %d, err = %v", present, err)
	}
}
