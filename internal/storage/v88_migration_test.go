// These tests cover the version 88 Back Office notice refresh: a fresh
// database ends up with the current notice text (version 86's seed runs first
// and this update replaces it), a database made at version 87 has its stored
// notice replaced while its own workspaces keep their text, and a rewound
// database that already carries the new text upgrades cleanly.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV88FreshDatabaseHasCurrentNotice checks a fresh database carries the
// current notice text: the version 86 seed runs first and this migration
// replaces its text, so new installations and upgraded ones agree.
func TestV88FreshDatabaseHasCurrentNotice(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var instructions string
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read seeded workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("fresh database notice text is not the current notice")
	}
}

// TestV88UpgradeFrom87 checks a version 87 database keeps its rows but has the
// system workspace's stored notice replaced with the current text, while a
// user workspace keeps its own instructions untouched.
func TestV88UpgradeFrom87(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Put the database back into the version 87 shape: the old notice text on
	// the system workspace, plus a user workspace of its own.
	if _, err := db.Exec(`UPDATE workspaces SET instructions = ? WHERE system = 1`, backOfficeNotice); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at, system, hidden)
			VALUES ('ffffffffffffffffffffffffffffffff', 'Mine', 'mine', 'keep me', 'now', 'now', 0, 0)`,
		`PRAGMA user_version = 87`,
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
	// The stored notice was actually replaced, not left at the old text.
	var instructions string
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read system workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("upgraded notice text was not updated to the current notice")
	}
	// The user's own workspace survived, unmodified and not system-owned.
	var userText string
	var system int
	if err := db.QueryRow(`SELECT instructions, system FROM workspaces WHERE id = 'ffffffffffffffffffffffffffffffff'`).Scan(&userText, &system); err != nil {
		t.Fatalf("read user workspace: %v", err)
	}
	if userText != "keep me" || system != 0 {
		t.Errorf("user workspace = %q, system %d", userText, system)
	}
}

// TestV88RewindIdempotent checks a database rewound to version 87 that already
// carries the current notice text upgrades cleanly and keeps exactly one
// system workspace.
func TestV88RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 87`); err != nil {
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
	var n int
	if err := db.QueryRow(`SELECT instructions FROM workspaces WHERE system = 1`).Scan(&instructions); err != nil {
		t.Fatalf("read system workspace: %v", err)
	}
	if instructions != backOfficeNoticeV98 {
		t.Errorf("rewound database notice text changed")
	}
	if err := db.QueryRow(`SELECT count(*) FROM workspaces WHERE system = 1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("system workspaces = %d (%v)", n, err)
	}
}
