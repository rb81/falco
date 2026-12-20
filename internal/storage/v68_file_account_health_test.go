// This file tests file-account health invalidation and migration without changing other adapters' health.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

const healthTestGrant = `INSERT INTO file_target_approvals
 (instance_id, backend, plugin_digest, endpoint, root, server_root, host_key_pin,
  allow_private_network, peer_identity_confirmed, server_root_confirmed, approved_at)
 VALUES ('files-instance', 'webdav', zeroblob(32), 'https://example.invalid:443',
  '/dav', '', '', 0, 0, 0, 1)`

// TestFileHealthInvalidatesEveryConfigurationAndApprovalChange covers instance, secret-update, access and grant mutations.
func TestFileHealthInvalidatesEveryConfigurationAndApprovalChange(t *testing.T) {
	tests := []struct {
		name, prepare, change string
	}{
		{"settings", "", `UPDATE plugin_instances SET settings_json = '{"root":"/new"}' WHERE id = 'files-instance'`},
		{"secret-only settings update", "", `UPDATE plugin_instances SET settings_json = settings_json WHERE id = 'files-instance'`},
		{"enabled", "", `UPDATE plugin_instances SET enabled = 0 WHERE id = 'files-instance'`},
		{"digest", "", `UPDATE plugin_instances SET approved_digest = randomblob(32) WHERE id = 'files-instance'`},
		{"http approval", "", `UPDATE plugin_instances SET approved_http_insecure = 1 WHERE id = 'files-instance'`},
		{"network approval", "", `UPDATE plugin_instances SET approved_private_net = 1 WHERE id = 'files-instance'`},
		{"plugin identity", "", `UPDATE plugin_instances SET plugin_id = 'other-files-plugin' WHERE id = 'files-instance'`},
		{"plugin version", "", `UPDATE plugin_instances SET plugin_version = '1.1.0' WHERE id = 'files-instance'`},
		{"access insert", "", `INSERT INTO instance_access(instance_id, level, updated_at) VALUES ('files-instance', 'read', 'now')`},
		{"access update", `INSERT INTO instance_access(instance_id, level, updated_at) VALUES ('files-instance', 'full', 'now')`,
			`UPDATE instance_access SET level = 'read' WHERE instance_id = 'files-instance'`},
		{"access delete", `INSERT INTO instance_access(instance_id, level, updated_at) VALUES ('files-instance', 'full', 'now')`,
			`DELETE FROM instance_access WHERE instance_id = 'files-instance'`},
		{"grant insert", "", healthTestGrant},
		{"grant update", healthTestGrant, `UPDATE file_target_approvals SET allow_private_network = 1 WHERE instance_id = 'files-instance'`},
		{"grant revoke", healthTestGrant, `DELETE FROM file_target_approvals WHERE instance_id = 'files-instance'`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			db, err := Open(ctx, filepath.Join(t.TempDir(), "health.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "files-instance")
			if _, err := db.ExecContext(ctx, `INSERT INTO plugins
				(id, version, adapter, digest, source, metadata_json, built_in, created_at)
				VALUES ('other-files-plugin', '1.0.0', 'files', zeroblob(32), 'source', '{}', 0, 'now'),
				('files-plugin', '1.1.0', 'files', zeroblob(32), 'source', '{}', 0, 'now')`); err != nil {
				t.Fatal(err)
			}
			if test.prepare != "" {
				if _, err := db.ExecContext(ctx, test.prepare); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO instance_health VALUES ('files-instance', 'ok', 'checked', 'now')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, test.change); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM instance_health WHERE instance_id = 'files-instance'`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("health after configuration/approval change = %d, %v", count, err)
			}
		})
	}
}

// insertNonFileHealth creates an unrelated adapter's successful check.
func insertNonFileHealth(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO plugins
		(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('other-plugin', '1.0.0', 'calendar', zeroblob(32), 'source', '{}', 0, 'now')`); err != nil {
		t.Fatal(err)
	}
	insertFilesInstance(t, ctx, db, "other-plugin", "other-instance")
	if _, err := db.ExecContext(ctx, `INSERT INTO instance_health VALUES ('other-instance', 'ok', 'checked', 'now')`); err != nil {
		t.Fatal(err)
	}
}

// TestFileHealthInvalidationPreservesOtherAdapters prevents unrelated health behavior from changing.
func TestFileHealthInvalidationPreservesOtherAdapters(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "other-health.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insertNonFileHealth(t, ctx, db)
	for _, statement := range []string{
		`UPDATE plugin_instances SET settings_json = '{}', enabled = 0, approved_digest = randomblob(32), approved_private_net = 1 WHERE id = 'other-instance'`,
		`INSERT INTO instance_access(instance_id, level, updated_at) VALUES ('other-instance', 'full', 'now')`,
		`UPDATE instance_access SET level = 'read' WHERE instance_id = 'other-instance'`,
		`DELETE FROM instance_access WHERE instance_id = 'other-instance'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM instance_health WHERE instance_id = 'other-instance'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unrelated adapter health was invalidated: %d, %v", count, err)
	}
}

// TestV68ClearsUnboundHistoricalFileChecks retires old file health while preserving unrelated historical checks.
func TestV68ClearsUnboundHistoricalFileChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v67-health.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	insertFilesPluginAndInstance(t, ctx, db, "files-plugin", "files-instance")
	insertNonFileHealth(t, ctx, db)
	for _, trigger := range fileAccountHealthTriggers {
		if _, err := db.ExecContext(ctx, `DROP TRIGGER `+triggerName(trigger)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO instance_health VALUES ('files-instance', 'ok', 'checked', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version = 67`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var fileChecks, otherChecks int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE instance_id = 'files-instance'),
		count(*) FILTER (WHERE instance_id = 'other-instance') FROM instance_health`).Scan(&fileChecks, &otherChecks); err != nil {
		t.Fatal(err)
	}
	if fileChecks != 0 || otherChecks != 1 {
		t.Fatalf("migrated historical checks: file=%d other=%d", fileChecks, otherChecks)
	}
}

// TestV68RejectsMissingHealthInvalidation refuses to reopen a schema that could retain stale successful checks.
func TestV68RejectsMissingHealthInvalidation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "missing-health-trigger.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER file_health_invalidate_on_instance_change`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := Open(ctx, path)
	if err == nil {
		reopened.Close()
		t.Fatal("reopened schema without required health invalidation")
	}
}
