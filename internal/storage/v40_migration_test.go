// This file tests the version 40 step that adds the plugin record table.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpgradeToV40AddsRecordTable upgrades a version 39 database and checks the
// table's key (one id per workspace), its limits and that deleting an instance
// deletes its records.
func TestUpgradeToV40AddsRecordTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v40.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE plugin_records; PRAGMA user_version = 39`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version %d, %v", version, err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('p', '1.0.0', 'channel', CAST(? AS BLOB), 'src', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('i', 'p', '1.0.0', 'I', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	insert := func(instance, id string, workspace any, data string) error {
		_, err := db.Exec(`INSERT INTO plugin_records(instance_id, collection, id, workspace_id, data, bytes, updated_at) VALUES (?, 'c', ?, ?, ?, 1, 'now')`,
			instance, id, workspace, data)
		return err
	}
	if err := insert("i", "r", nil, `{}`); err != nil {
		t.Fatal(err)
	}
	if err := insert("i", "r", "w1", `{}`); err != nil {
		t.Fatalf("same id in a workspace: %v", err)
	}
	if insert("i", "r", nil, `{}`) == nil || insert("i", "r", "w1", `{}`) == nil {
		t.Fatal("duplicate id in the same workspace accepted")
	}
	if insert("missing", "r", nil, `{}`) == nil {
		t.Fatal("record of an unknown instance accepted")
	}
	if insert("i", "x", nil, `not json`) == nil {
		t.Fatal("invalid json accepted")
	}
	if _, err := db.Exec(`DELETE FROM plugin_instances WHERE id = 'i'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_records`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("records left after instance delete: %d %v", n, err)
	}
}

// TestUpgradeToV41AddsProviderColumns upgrades a version 40 database and
// checks the provider is local with no consent by default and that the
// provider value is constrained. (Version 44 later renames the provider
// columns, so the final state is read through their new names.)
func TestUpgradeToV41AddsProviderColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v41.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"provider", "provider_instance", "provider_model", "provider_dims", "provider_consent", "provider_consent_at"} {
		if _, err := db.Exec(`ALTER TABLE embed_settings DROP COLUMN ` + c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 40`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if db, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var provider string
	var consent int64
	if err := db.QueryRow(`SELECT provider, provider_consent_at FROM embed_settings`).Scan(&provider, &consent); err != nil || provider != "local" || consent != 0 {
		t.Fatalf("defaults: %q %d %v", provider, consent, err)
	}
	if _, err := db.Exec(`UPDATE embed_settings SET provider = 'other'`); err == nil {
		t.Fatal("accepted an unknown provider")
	}
}
