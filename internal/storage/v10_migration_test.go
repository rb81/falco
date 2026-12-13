// These tests verify upgrading from version 9 to version 10 and validating v10 tables.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestVersionTenMigrationAndValidation verifies v9 upgrades cleanly and missing v10 tables fail.
func TestVersionTenMigrationAndValidation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v10.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a version-9 database before v10 tables existed.
	if _, err := db.Exec(`
		DROP TABLE worker_call_logs;
		DROP TABLE runtime_settings;
		DROP TABLE model_catalog_cache;
		DROP TABLE worker_models;
		DROP TABLE model_roles;
		DROP TABLE mcp_tools;
		DROP TABLE plugin_instances;
		DROP TABLE plugins;
		PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade v9 -> v10 failed: %v", err)
	}
	var version int
	if err := upgraded.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		upgraded.Close()
		t.Fatalf("got version %d, want %d (err=%v)", version, CurrentSchemaVersion, err)
	}
	// Dropping a v10 table must fail validation on subsequent open rather than silently recreating it.
	if _, err := upgraded.Exec(`DROP TABLE mcp_tools`); err != nil {
		upgraded.Close()
		t.Fatal(err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, path); err == nil {
		reopened.Close()
		t.Fatal("reopened database with missing v10 table")
	}

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var count int
	if err := raw.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='mcp_tools'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("missing table recreated: %d, %v", count, err)
	}
}

// TestPluginVersionsAreImmutable verifies stored plugin rows cannot be changed or removed.
func TestPluginVersionsAreImmutable(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "immutable.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('p', '1', 'mcp', zeroblob(32), 'src', '{}', 1, 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE plugins SET source = 'changed'`); err == nil {
		t.Fatal("plugin source was updated")
	}
	if _, err := db.Exec(`DELETE FROM plugins`); err == nil {
		t.Fatal("plugin row was deleted")
	}
}
