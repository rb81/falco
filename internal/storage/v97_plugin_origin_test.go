// This file tests the plugin origins migration.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV97AddsPluginOrigins upgrades a version 96 database that holds installed
// plugins and checks the backfill classifies each row by where it came from:
// a store package for the same id and version means a registry install,
// any other official row is bundled, and a user row is user.
func TestV97AddsPluginOrigins(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	// Rebuild the state a version 96 database would be in: no origins table,
	// four installed plugins and one downloaded store package.
	for _, stmt := range []string{
		`DROP TABLE plugin_origins`,
		`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at) VALUES
			('plug-bundled', '1.0.0', 'calendar', zeroblob(32), 'x', '{}', 1, '2026-01-01T00:00:00Z'),
			('plug-registry', '1.1.0', 'calendar', zeroblob(32), 'x', '{}', 1, '2026-01-01T00:00:00Z'),
			('plug-hybrid', '1.0.0', 'calendar', zeroblob(32), 'x', '{}', 1, '2026-01-01T00:00:00Z'),
			('plug-user', '1.0.0', 'calendar', zeroblob(32), 'x', '{}', 0, '2026-01-01T00:00:00Z')`,
		// The registry install downloaded its version; the hybrid plugin only
		// downloaded a NEWER version, so its bundled row must stay bundled.
		`INSERT INTO plugin_store_packages(plugin_id, version, zip_data, zip_sha256, fetched_at) VALUES
			('plug-registry', '1.1.0', x'00', 'abc', '2026-01-01T00:00:00Z'),
			('plug-hybrid', '2.0.0', x'00', 'def', '2026-01-01T00:00:00Z')`,
		`PRAGMA user_version = 96`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, `SELECT plugin_id, version, origin FROM plugin_origins ORDER BY plugin_id`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for rows.Next() {
			var id, version, origin string
			if err := rows.Scan(&id, &version, &origin); err != nil {
				t.Fatal(err)
			}
			got[id+"@"+version] = origin
		}
		rows.Close()
		want := map[string]string{
			"plug-bundled@1.0.0":  "bundled",
			"plug-registry@1.1.0": "registry",
			"plug-hybrid@1.0.0":   "bundled",
			"plug-user@1.0.0":     "user",
		}
		if len(got) != len(want) {
			t.Fatalf("origins = %v, want %v", got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("origin of %s = %q, want %q", k, got[k], v)
			}
		}

		var v int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil || v != CurrentSchemaVersion {
			t.Fatalf("version %d %v", v, err)
		}
		db.Close()
	}

	// The foreign key cascades: removing a plugin removes its origin rows.
	// The plugin_removal marker disarms the immutability trigger, as
	// uninstall does.
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`INSERT INTO plugin_removal(plugin_id) VALUES ('plug-user')`,
		`DELETE FROM plugins WHERE id = 'plug-user'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM plugin_origins WHERE plugin_id = 'plug-user'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("origin row survived the plugin delete: %d %v", n, err)
	}
}
