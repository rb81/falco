// This migration stores explicit remote file target approvals.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var fileTargetApprovalTables = []auxiliaryTable{
	{"file_target_approvals", `CREATE TABLE file_target_approvals (
 instance_id TEXT PRIMARY KEY NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 backend TEXT NOT NULL CHECK(length(backend) BETWEEN 1 AND 64 AND backend NOT GLOB '*[^a-z0-9-]*'),
 plugin_digest BLOB NOT NULL CHECK(typeof(plugin_digest) = 'blob' AND length(plugin_digest) = 32),
 endpoint TEXT NOT NULL CHECK(length(CAST(endpoint AS BLOB)) BETWEEN 1 AND 2048),
 root TEXT NOT NULL CHECK(length(CAST(root AS BLOB)) BETWEEN 1 AND 4096),
 server_root TEXT NOT NULL CHECK(length(CAST(server_root AS BLOB)) <= 4096),
 host_key_pin TEXT NOT NULL CHECK(length(CAST(host_key_pin AS BLOB)) <= 256),
 allow_private_network INTEGER NOT NULL CHECK(allow_private_network IN (0, 1)),
 peer_identity_confirmed INTEGER NOT NULL CHECK(peer_identity_confirmed IN (0, 1)),
 server_root_confirmed INTEGER NOT NULL CHECK(server_root_confirmed IN (0, 1)),
 approved_at INTEGER NOT NULL CHECK(typeof(approved_at) = 'integer')
)`},
}

const fileTargetApprovalInvalidateOnConfigChange = `CREATE TRIGGER file_target_approval_invalidate_on_config_change
AFTER UPDATE OF plugin_id, plugin_version, approved_digest, approved_http_insecure,
 approved_private_net, settings_json ON plugin_instances
BEGIN
 DELETE FROM file_target_approvals WHERE instance_id = NEW.id;
END`

var fileTargetReferenceInvalidationTriggers = []string{
	`CREATE TRIGGER file_references_invalidate_on_target_insert
AFTER INSERT ON file_target_approvals
BEGIN
 DELETE FROM file_references WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_references_invalidate_on_target_update
AFTER UPDATE ON file_target_approvals
BEGIN
 DELETE FROM file_references WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_references_invalidate_on_target_delete
AFTER DELETE ON file_target_approvals
BEGIN
 DELETE FROM file_references WHERE instance_id = OLD.instance_id;
END`,
}

// migrateV64 installs host-controlled endpoint approval storage and its invalidation triggers.
func migrateV64(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 66 {
		var acknowledgementColumns int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('file_target_approvals')
			WHERE name = 'non_atomic_mutations_accepted'`).Scan(&acknowledgementColumns); err != nil {
			return fmt.Errorf("inspect file target approvals: %w", err)
		}
		if acknowledgementColumns == 0 {
			if err := installTableGroup(ctx, tx, fileTargetApprovalTables, version >= 64); err != nil {
				return fmt.Errorf("install file target approvals: %w", err)
			}
		}
	}
	if err := installValidatedTrigger(ctx, tx, fileTargetApprovalInvalidateOnConfigChange, version >= 64); err != nil {
		return err
	}
	for _, trigger := range fileTargetReferenceInvalidationTriggers {
		if err := installValidatedTrigger(ctx, tx, trigger, version >= 64); err != nil {
			return err
		}
	}
	if version < 64 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 64`); err != nil {
			return fmt.Errorf("set schema version 64: %w", err)
		}
	}
	return nil
}

// installValidatedTrigger creates a trigger during migration and validates it on later opens.
func installValidatedTrigger(ctx context.Context, tx *sql.Tx, expected string, required bool) error {
	name := triggerName(expected)
	var actual string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = ?`, name).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		if required {
			return fmt.Errorf("missing required trigger %s", name)
		}
		if _, err := tx.ExecContext(ctx, expected); err != nil {
			return fmt.Errorf("create trigger %s: %w", name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect trigger %s: %w", name, err)
	}
	if normalizeSchema(actual) != normalizeSchema(expected) {
		return fmt.Errorf("incompatible trigger %s", name)
	}
	return nil
}

// triggerName reads the declared name from a trusted migration statement.
func triggerName(definition string) string {
	const prefix = "CREATE TRIGGER "
	rest := definition[len(prefix):]
	for i, r := range rest {
		if r == '\n' || r == ' ' {
			return rest[:i]
		}
	}
	return rest
}
