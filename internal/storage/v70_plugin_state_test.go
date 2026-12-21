// This file tests the plugin_state migration.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV70AddsPluginState upgrades a version 69 database twice and checks the table works.
func TestV70AddsPluginState(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`DROP TABLE plugin_state`, `PRAGMA user_version=69`} {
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
		if _, err := db.ExecContext(ctx, `INSERT INTO plugin_state(plugin_id, enabled) VALUES ('p', 0)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO plugin_state(plugin_id, enabled) VALUES ('q', 2)`); err == nil {
			t.Fatal("enabled outside 0/1 was accepted")
		}
		var v int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil || v != CurrentSchemaVersion {
			t.Fatalf("version %d %v", v, err)
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM plugin_state`); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}
