// This file tests invalidation of stale file references and the removal of the managed-file tables.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestFileReferencesInvalidateWhenInstanceConfigChanges prevents stale locators surviving settings updates.
func TestFileReferencesInvalidateWhenInstanceConfigChanges(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "references.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "files-instance")
	if _, err := db.ExecContext(ctx, `INSERT INTO file_references
		(id, instance_id, plugin_id, plugin_version, kind, locator, name, size, modified_at, etag, expires_at, created_at)
		VALUES ('abcdefghijklmnopqrstuv', 'files-instance', 'files-plugin', '1.0.0',
			'file', 'remote/path', 'report.txt', 12, '', 'tag', 9999999999, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = ? WHERE id = ?`,
		`{"root":"https://example.invalid/new-root"}`, "files-instance"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_references WHERE instance_id = 'files-instance'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("references after settings change = %d, %v", count, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO file_references
		(id, instance_id, plugin_id, plugin_version, kind, locator, name, size, modified_at, etag, expires_at, created_at)
		VALUES ('bcdefghijklmnopqrstuvw', 'files-instance', 'files-plugin', '1.0.0',
			'file', 'remote/path', 'report.txt', 12, '', 'tag', 9999999999, 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE plugin_instances SET approved_private_net = 1 WHERE id = ?`, "files-instance"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_references WHERE instance_id = 'files-instance'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("references after network approval change = %d, %v", count, err)
	}
}

// insertFilesPluginAndInstance creates one minimal files instance for storage tests.
func insertFilesPluginAndInstance(t *testing.T, ctx context.Context, db *sql.DB, pluginID, instanceID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO plugins
		(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES (?, '1.0.0', 'files', zeroblob(32), 'source', '{}', 0, 'now')`, pluginID); err != nil {
		t.Fatal(err)
	}
	insertFilesInstance(t, ctx, db, pluginID, instanceID)
}

// insertFilesInstance adds an instance bound to the fixture plugin.
func insertFilesInstance(t *testing.T, ctx context.Context, db *sql.DB, pluginID, instanceID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO plugin_instances
		(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at)
		VALUES (?, ?, '1.0.0', 'Files', 1, 1, '{}', zeroblob(32), 'now', 'now')`, instanceID, pluginID); err != nil {
		t.Fatal(err)
	}
}

// TestV71DropsManagedFileTables checks that a current database has none of the retired managed-file objects.
func TestV71DropsManagedFileTables(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'managed_file%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("managed file objects left = %d, %v", left, err)
	}
}

// TestV71UpgradeDropsExistingManagedFileData upgrades a version 70 database that still has the managed-file tables.
func TestV71UpgradeDropsExistingManagedFileData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range append(append([]auxiliaryTable{}, managedFileRootLifecycleTables...), managedFileCleanupTables...) {
		if _, err := db.ExecContext(ctx, table.sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, managedFileCleanupIndex); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 70`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer db.Close()
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'managed_file%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("managed file objects left = %d, %v", left, err)
	}
}
