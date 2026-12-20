// This file tests remote target grant persistence and reference invalidation.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestFileTargetApprovalChangesInvalidateReferences protects cached locators from target reuse.
func TestFileTargetApprovalChangesInvalidateReferences(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "targets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "files-instance")
	if _, err := db.ExecContext(ctx, `INSERT INTO file_target_approvals
		(instance_id, backend, plugin_digest, endpoint, root, server_root, host_key_pin,
		 allow_private_network, peer_identity_confirmed, server_root_confirmed, approved_at)
		VALUES ('files-instance', 'webdav', zeroblob(32), 'https://example.invalid:443',
		 '/dav', '', '', 0, 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	insertTargetTestReference(t, ctx, db, "abcdefghijklmnopqrstuv")
	if _, err := db.ExecContext(ctx, `UPDATE file_target_approvals SET root = '/other' WHERE instance_id = 'files-instance'`); err != nil {
		t.Fatal(err)
	}
	assertNoTargetTestReferences(t, ctx, db)

	insertTargetTestReference(t, ctx, db, "bcdefghijklmnopqrstuvw")
	if _, err := db.ExecContext(ctx, `DELETE FROM file_target_approvals WHERE instance_id = 'files-instance'`); err != nil {
		t.Fatal(err)
	}
	assertNoTargetTestReferences(t, ctx, db)

	if _, err := db.ExecContext(ctx, `INSERT INTO file_target_approvals
		(instance_id, backend, plugin_digest, endpoint, root, server_root, host_key_pin,
		 allow_private_network, peer_identity_confirmed, server_root_confirmed, approved_at)
		VALUES ('files-instance', 'webdav', zeroblob(32), 'https://example.invalid:443',
		 '/dav', '', '', 0, 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = ? WHERE id = 'files-instance'`,
		`{"root_url":"https://example.invalid/other"}`); err != nil {
		t.Fatal(err)
	}
	var approvals int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_target_approvals WHERE instance_id = 'files-instance'`).Scan(&approvals); err != nil || approvals != 0 {
		t.Fatalf("approvals after settings change = %d, %v", approvals, err)
	}
}

// TestV66AddsAnUnacceptedDefaultToExistingTargetGrants preserves old approvals without inferring consent.
func TestV66AddsAnUnacceptedDefaultToExistingTargetGrants(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v65-targets.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "files-instance")
	if _, err := db.ExecContext(ctx, `INSERT INTO file_target_approvals
		(instance_id, backend, plugin_digest, endpoint, root, server_root, host_key_pin,
		 allow_private_network, peer_identity_confirmed, server_root_confirmed, approved_at)
		VALUES ('files-instance', 'sftp', zeroblob(32), 'files.example.com:22',
		 '/account/docs', '/account', 'SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
		 0, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `ALTER TABLE file_target_approvals
		DROP COLUMN create_only_writes_accepted`); err != nil {
		_ = raw.Close()
		t.Fatalf("restore v65 target grant shape: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `ALTER TABLE file_target_approvals
		DROP COLUMN non_atomic_mutations_accepted`); err != nil {
		_ = raw.Close()
		t.Fatalf("restore v65 target grant shape: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `PRAGMA user_version = 65`); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("migrate existing v65 grant: %v", err)
	}
	defer db.Close()
	var accepted, createAccepted bool
	if err := db.QueryRowContext(ctx, `SELECT non_atomic_mutations_accepted, create_only_writes_accepted
		FROM file_target_approvals WHERE instance_id = 'files-instance'`).Scan(&accepted, &createAccepted); err != nil {
		t.Fatal(err)
	}
	if accepted || createAccepted {
		t.Fatal("v65 target grant was upgraded with mutation or create-only consent")
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, %v; want %d", version, err, CurrentSchemaVersion)
	}
}

// insertTargetTestReference creates a cached file locator for trigger tests.
func insertTargetTestReference(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO file_references
		(id, instance_id, plugin_id, plugin_version, kind, locator, name, size, modified_at, etag, expires_at, created_at)
		VALUES (?, 'files-instance', 'files-plugin', '1.0.0', 'file', 'item', 'item.txt', 1, '', 'tag', 9999999999, 1)`, id); err != nil {
		t.Fatal(err)
	}
}

// assertNoTargetTestReferences verifies a grant change discarded all cached locators.
func assertNoTargetTestReferences(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_references WHERE instance_id = 'files-instance'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("file references after target change = %d, %v", count, err)
	}
}
