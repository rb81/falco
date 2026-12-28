// These tests cover the version 86 Back Office workspace: a fresh database has
// the system and hidden columns on workspaces and exactly one seeded system
// workspace, a database made at version 85 gains the columns and the seed
// without losing its own workspaces, and a rewound database that already has
// them upgrades cleanly without seeding a second workspace.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestV86SeedsBackOffice checks a fresh database carries the flags and one
// system-owned Back Office workspace with its notice text. The notice has
// been refreshed since version 86 seeded it (version 88), so a fresh database
// carries the current text.
func TestV86SeedsBackOffice(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertV86Schema(t, db)
	var name, instructions string
	var system, hidden int
	err = db.QueryRow(`SELECT name, instructions, system, hidden FROM workspaces WHERE system = 1`).Scan(&name, &instructions, &system, &hidden)
	if err != nil {
		t.Fatalf("read seeded workspace: %v", err)
	}
	if name != backOfficeName || instructions != backOfficeNoticeV88 || hidden != 0 {
		t.Errorf("seeded workspace = %q, hidden %d, notice matches: %v", name, hidden, instructions == backOfficeNoticeV88)
	}
}

// TestV86UpgradeFrom85 checks a version 85 database gains the columns and the
// seed while its own workspaces keep their rows and stay user-owned.
func TestV86UpgradeFrom85(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Put the database back into the version 85 shape: no flag columns and no
	// system workspace, but a user workspace of its own.
	for _, stmt := range []string{
		`DELETE FROM workspaces WHERE system = 1`,
		`ALTER TABLE workspaces DROP COLUMN system`,
		`ALTER TABLE workspaces DROP COLUMN hidden`,
		`INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at)
			VALUES ('ffffffffffffffffffffffffffffffff', 'Mine', 'mine', 'keep me', 'now', 'now')`,
		`PRAGMA user_version = 85`,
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
	assertV86Schema(t, db)
	// The user's own workspace survived, unmodified and not system-owned.
	var instructions string
	var system int
	if err := db.QueryRow(`SELECT instructions, system FROM workspaces WHERE id = 'ffffffffffffffffffffffffffffffff'`).Scan(&instructions, &system); err != nil {
		t.Fatalf("read user workspace: %v", err)
	}
	if instructions != "keep me" || system != 0 {
		t.Errorf("user workspace = %q, system %d", instructions, system)
	}
}

// TestV86RewindIdempotent checks a database rewound to version 85 that already
// has the columns and the seeded workspace upgrades cleanly and seeds nothing
// twice.
func TestV86RewindIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 85`); err != nil {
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
	assertV86Schema(t, db)
}

// TestV86SeedNameConflict checks the seed picks a free name when the user
// already has a workspace called Back Office, instead of failing the upgrade.
func TestV86SeedNameConflict(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DELETE FROM workspaces WHERE system = 1`,
		`INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at, system, hidden)
			VALUES ('eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee', 'Back Office', 'back office', '', 'now', 'now', 0, 0)`,
		`PRAGMA user_version = 85`,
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
	assertV86Schema(t, db)
	var name string
	if err := db.QueryRow(`SELECT name FROM workspaces WHERE system = 1`).Scan(&name); err != nil {
		t.Fatalf("read seeded workspace: %v", err)
	}
	if name == backOfficeName {
		t.Errorf("seeded workspace took the conflicting name %q", name)
	}
}

// assertV86Schema checks the flag columns exist and exactly one system
// workspace is present.
func assertV86Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	var n int
	for _, col := range []string{"system", "hidden"} {
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('workspaces') WHERE name = ?`, col).Scan(&n); err != nil || n != 1 {
			t.Errorf("workspaces.%s column count = %d (%v)", col, n, err)
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM workspaces WHERE system = 1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("system workspaces = %d (%v)", n, err)
	}
}
