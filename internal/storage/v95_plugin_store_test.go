// This file tests the plugin store migration.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV95AddsPluginStore upgrades a version 94 database twice and checks the tables work.
func TestV95AddsPluginStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`DROP TABLE plugin_store_state`, `DROP TABLE plugin_store_cache`, `PRAGMA user_version=94`} {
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
		if _, err := db.ExecContext(ctx, `INSERT INTO plugin_store_state(id, enabled, terms_version) VALUES (1, 1, '2026-12-30')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO plugin_store_state(id, enabled, terms_version) VALUES (2, 1, '')`); err == nil {
			t.Fatal("a second state row was accepted")
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO plugin_store_cache(id, index_data, etag, fetched_at) VALUES (1, x'00', 'e', '2026-12-30T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		var v int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil || v != CurrentSchemaVersion {
			t.Fatalf("version %d %v", v, err)
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM plugin_store_state`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM plugin_store_cache`); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}
