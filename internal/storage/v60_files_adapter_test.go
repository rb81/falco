// This file tests adding the files adapter without losing plugin data.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestV60AddsFilesAdapterKeepsPluginRows upgrades the previous adapter check in place.
func TestV60AddsFilesAdapterKeepsPluginRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "files-adapter.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('legacy-plugin', '1.0.0', 'voice', CAST(? AS BLOB), 'source', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable,
		settings_json, approved_digest, created_at, updated_at)
		VALUES ('legacy-instance', 'legacy-plugin', '1.0.0', 'Existing', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	downgradePluginsTable(t, path, voiceAdapterCheck, 59)

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var count, version int
	if err := db.QueryRow(`SELECT count(*) FROM plugins`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("plugin rows = %d, %v", count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM plugin_instances`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("instance rows = %d, %v", count, err)
	}
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('files-plugin', '1.0.0', 'files', CAST(? AS BLOB), 'source', '{}', 0, 'now')`, digest); err != nil {
		t.Fatalf("files adapter rejected after upgrade: %v", err)
	}
	if rows, err := db.Query(`PRAGMA foreign_key_check`); err != nil {
		t.Fatal(err)
	} else {
		defer rows.Close()
		if rows.Next() {
			t.Fatal("foreign key violations after upgrade")
		}
	}
}

// TestV60RejectsUnrecognizedPluginSchema preserves a customized adapter check on migration failure.
func TestV60RejectsUnrecognizedPluginSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "incompatible.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	downgradePluginsTable(t, path, strings.Replace(voiceAdapterCheck, "'voice'))", "'voice', 'other'))", 1), 59)

	if _, err := Open(ctx, path); err == nil {
		t.Fatal("expected an incompatible plugin schema to reject migration")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 59 {
		t.Fatalf("schema version after failed migration = %d, %v", version, err)
	}
	var definition string
	if err := raw.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='plugins'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, "'other'") {
		t.Fatal("failed migration changed the unrecognized plugin table")
	}
}

// downgradePluginsTable replaces the adapter constraint to model a previous database.
func downgradePluginsTable(t *testing.T, path, adapterCheck string, version int) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var current string
	for _, table := range applicationTables {
		if table.name == "plugins" {
			current = table.sql
			break
		}
	}
	legacy := strings.Replace(current, currentAdapterCheck, adapterCheck, 1)
	if legacy == current {
		t.Fatal("could not construct previous plugin table")
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE plugins_backup AS SELECT * FROM plugins`,
		`DROP TABLE plugins`,
		legacy,
		`INSERT INTO plugins SELECT * FROM plugins_backup`,
		`DROP TABLE plugins_backup`,
		`PRAGMA user_version = ` + strconv.Itoa(version),
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}
