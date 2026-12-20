// This file tests detached managed roots and invalidation of stale file references.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestManagedRootsDetachAcrossDeletionAndUninstall preserves roots without reusing bindings.
func TestManagedRootsDetachAcrossDeletionAndUninstall(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "roots.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "first-instance")
	oldRoot := "0123456789abcdef0123456789abcdef"
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at) VALUES (?, 1)`, oldRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_root_bindings(instance_id, root_id, created_at)
		VALUES ('first-instance', ?, 1)`, oldRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM plugin_instances WHERE id = 'first-instance'`); err != nil {
		t.Fatal(err)
	}

	var bindings int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings`).Scan(&bindings); err != nil || bindings != 0 {
		t.Fatalf("bindings after account deletion = %d, %v", bindings, err)
	}
	var retained int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, oldRoot).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("retained root after account deletion = %d, %v", retained, err)
	}

	insertFilesInstance(t, ctx, db, "files-plugin", "first-instance")
	newRoot := "abcdef0123456789abcdef0123456789"
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at) VALUES (?, 2)`, newRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_root_bindings(instance_id, root_id, created_at)
		VALUES ('first-instance', ?, 2)`, newRoot); err != nil {
		t.Fatal(err)
	}
	var attached string
	if err := db.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = 'first-instance'`).Scan(&attached); err != nil ||
		attached != newRoot || attached == oldRoot {
		t.Fatalf("recreated account root = %q, %v", attached, err)
	}

	insertFilesInstance(t, ctx, db, "files-plugin", "second-instance")
	uninstallRoot := "fedcba9876543210fedcba9876543210"
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at) VALUES (?, 3)`, uninstallRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO managed_file_root_bindings(instance_id, root_id, created_at)
		VALUES ('second-instance', ?, 3)`, uninstallRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM plugin_instances WHERE plugin_id = 'files-plugin'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings`).Scan(&bindings); err != nil || bindings != 0 {
		t.Fatalf("bindings after plugin uninstall = %d, %v", bindings, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots`).Scan(&retained); err != nil || retained != 3 {
		t.Fatalf("roots after plugin uninstall = %d, %v", retained, err)
	}
}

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

// TestV63MigrationDetachesOrphanedV62Roots preserves legacy roots but binds only live instances.
func TestV63MigrationDetachesOrphanedV62Roots(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v62-roots.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "live-instance")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`DROP TRIGGER managed_file_cleanup_only_detached`,
		`DROP TRIGGER managed_file_bind_rejects_cleanup`,
		`DROP TRIGGER managed_file_rebind_rejects_cleanup`,
		`DROP INDEX managed_file_cleanup_queue`,
		`DROP TABLE managed_file_cleanup_jobs`,
		`DROP TRIGGER file_references_invalidate_on_config_change`,
		`DROP TABLE managed_file_root_bindings`,
		`DROP TABLE managed_file_roots`,
		`CREATE TABLE managed_file_roots (
 instance_id TEXT PRIMARY KEY NOT NULL CHECK(length(CAST(instance_id AS BLOB)) BETWEEN 1 AND 128),
 root_id TEXT NOT NULL UNIQUE CHECK(length(root_id) = 32 AND root_id NOT GLOB '*[^0-9a-f]*'),
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer')
)`,
		`INSERT INTO managed_file_roots(instance_id, root_id, created_at)
			VALUES ('live-instance', '0123456789abcdef0123456789abcdef', 1)`,
		`INSERT INTO managed_file_roots(instance_id, root_id, created_at)
			VALUES ('already-removed', 'abcdef0123456789abcdef0123456789', 2)`,
		`PRAGMA user_version = 62`,
	}
	for _, statement := range statements {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			_ = raw.Close()
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrated roots = %d, %v", count, err)
	}
	var rootID string
	if err := db.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = 'live-instance'`).Scan(&rootID); err != nil ||
		rootID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("active migrated binding = %q, %v", rootID, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings WHERE root_id = 'abcdef0123456789abcdef0123456789'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphaned legacy root bindings = %d, %v", count, err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, %v", version, err)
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

// TestV63RejectsIncompatibleManagedRootSchema leaves partial schemas untouched.
func TestV63RejectsIncompatibleManagedRootSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bad-roots.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TRIGGER managed_file_cleanup_only_detached`,
		`DROP TRIGGER managed_file_bind_rejects_cleanup`,
		`DROP TRIGGER managed_file_rebind_rejects_cleanup`,
		`DROP INDEX managed_file_cleanup_queue`,
		`DROP TABLE managed_file_cleanup_jobs`,
		`DROP TRIGGER file_references_invalidate_on_config_change`,
		`DROP TABLE managed_file_root_bindings`,
		`DROP TABLE managed_file_roots`,
		`CREATE TABLE managed_file_roots(root_id TEXT)`,
		`PRAGMA user_version = 62`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("expected an incompatible v62 root schema to fail closed")
	}
	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 62 {
		t.Fatalf("schema version after failed migration = %d, %v", version, err)
	}
	var definition string
	if err := raw.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='managed_file_roots'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, "root_id TEXT") || strings.Contains(definition, "created_at INTEGER") {
		t.Fatalf("incompatible legacy root table was changed: %q", definition)
	}
}
