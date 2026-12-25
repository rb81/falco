// These tests cover the version 82 web-reading tables and the plugins table
// rebuild that accepts the reading adapter: a fresh database has them, and a
// database made before the reading adapter existed is upgraded without losing
// plugin or instance rows.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestV82ReadingTables checks the tables exist after a fresh open and that
// the upgrade re-runs cleanly from version 81.
func TestV82ReadingTables(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('p', '1.0.0', 'files', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('i', 'p', '1.0.0', 'I', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO reading_grants(instance_id, scope, scheme, host, port, path, query, created_at)
		VALUES ('i', 'host', 'https', 'example.com', 443, '', '', 'now')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Rewinding to version 81 without the tables makes the next open run the
	// migration again; the saved grant survives because the table is kept.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE reading_grants`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE reading_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 81`); err != nil {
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
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != CurrentSchemaVersion {
		t.Errorf("user_version = %d, want %d", version, CurrentSchemaVersion)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM reading_grants`).Scan(&n); err != nil {
		t.Errorf("reading_grants missing after the upgrade: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM reading_requests`).Scan(&n); err != nil {
		t.Errorf("reading_requests missing after the upgrade: %v", err)
	}
	// The reading adapter is accepted by the plugins table now.
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('r', '1.0.0', 'reading', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Errorf("reading adapter rejected after the upgrade: %v", err)
	}
	// Grants follow their instance: deleting it removes them.
	if _, err := db.Exec(`DELETE FROM plugin_instances WHERE id = 'i'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM reading_grants`).Scan(&n); err != nil || n != 0 {
		t.Errorf("grants after instance delete = %d, %v; want 0", n, err)
	}
}

// TestV82PluginsTableUpgradeKeepsRows downgrades a fresh database to the
// plugins definition from before the reading adapter existed, reopens it and
// checks the data survived and the reading adapter is accepted.
func TestV82PluginsTableUpgradeKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('mcp', '1.0.0', 'mcp', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('exa', 'mcp', '1.0.0', 'Exa', 1, 0, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var current string
	for _, tbl := range applicationTables {
		if tbl.name == "plugins" {
			current = tbl.sql
		}
	}
	previous := strings.Replace(current, currentAdapterCheck, previousAdapterCheck, 1)
	if previous == current {
		t.Fatal("test could not build the previous definition")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE b AS SELECT * FROM plugins`, `DROP TABLE plugins`, previous,
		`INSERT INTO plugins SELECT * FROM b`, `DROP TABLE b`,
		`DROP TABLE reading_grants`, `DROP TABLE reading_requests`, `PRAGMA user_version = 81`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('r', '1.0.0', 'reading', CAST('` + digest + `' AS BLOB), 's', '{}', 1, 'now')`); err == nil {
		t.Fatal("previous table should reject the reading adapter")
	}
	_ = raw.Close()

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugins`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("plugin rows after upgrade: %d, %v", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM plugin_instances`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("instance rows after upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('r', '1.0.0', 'reading', CAST(? AS BLOB), 's', '{}', 1, 'now')`, digest); err != nil {
		t.Fatalf("reading adapter rejected after upgrade: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM reading_grants`).Scan(&n); err != nil {
		t.Fatalf("reading_grants missing after upgrade: %v", err)
	}
}
