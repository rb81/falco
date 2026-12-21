// This migration separates durable managed roots from removable instance bindings.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var managedFileRootLifecycleTables = []auxiliaryTable{
	{"managed_file_roots", `CREATE TABLE managed_file_roots (
 root_id TEXT PRIMARY KEY NOT NULL CHECK(length(root_id) = 32 AND root_id NOT GLOB '*[^0-9a-f]*'),
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer')
)`},
	{"managed_file_root_bindings", `CREATE TABLE managed_file_root_bindings (
 instance_id TEXT PRIMARY KEY NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE
   CHECK(length(CAST(instance_id AS BLOB)) BETWEEN 1 AND 128),
 root_id TEXT NOT NULL UNIQUE REFERENCES managed_file_roots(root_id) ON DELETE RESTRICT,
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer')
)`},
}

const fileReferencesInvalidateOnConfigChange = `CREATE TRIGGER file_references_invalidate_on_config_change
AFTER UPDATE OF plugin_id, plugin_version, approved_digest, approved_http_insecure,
 approved_private_net, settings_json ON plugin_instances
BEGIN
 DELETE FROM file_references WHERE instance_id = NEW.id;
END`

// migrateV63 preserves v62 roots while binding them only to instances that still exist.
func migrateV63(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 63 {
		// The managed tables are dropped by v71, so they are no longer validated; only the trigger is.
		return installFileReferenceInvalidationTrigger(ctx, tx, true)
	}
	lifecyclePresent := false
	if version < 63 {
		rootsPresent, err := tableMatches(ctx, tx, managedFileRootLifecycleTables[0])
		bindingsPresent, bindingsErr := tableMatches(ctx, tx, managedFileRootLifecycleTables[1])
		lifecyclePresent = err == nil && bindingsErr == nil && rootsPresent && bindingsPresent
		if !lifecyclePresent {
			legacyPresent, legacyErr := tableMatches(ctx, tx, managedFileRootTables[0])
			if legacyErr != nil {
				return fmt.Errorf("inspect legacy managed roots: %w", legacyErr)
			}
			if !legacyPresent {
				return fmt.Errorf("incomplete managed root lifecycle schema")
			}
			if _, err := tx.ExecContext(ctx, `ALTER TABLE managed_file_roots RENAME TO managed_file_roots_v62`); err != nil {
				return fmt.Errorf("rename v62 managed roots: %w", err)
			}
			if err := installTableGroup(ctx, tx, managedFileRootLifecycleTables, false); err != nil {
				return fmt.Errorf("install managed root lifecycle schema: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at)
				SELECT root_id, created_at FROM managed_file_roots_v62`); err != nil {
				return fmt.Errorf("preserve managed roots: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO managed_file_root_bindings(instance_id, root_id, created_at)
				SELECT old.instance_id, old.root_id, old.created_at
				FROM managed_file_roots_v62 old
				JOIN plugin_instances current ON current.id = old.instance_id
				JOIN plugins p ON p.id = current.plugin_id AND p.version = current.plugin_version
					AND p.adapter = 'files'`); err != nil {
				return fmt.Errorf("bind active managed roots: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DROP TABLE managed_file_roots_v62`); err != nil {
				return fmt.Errorf("remove legacy managed root mappings: %w", err)
			}
		}
	}
	if err := installTableGroup(ctx, tx, managedFileRootLifecycleTables, version >= 63 || lifecyclePresent); err != nil {
		return fmt.Errorf("validate managed root lifecycle schema: %w", err)
	}
	if err := installFileReferenceInvalidationTrigger(ctx, tx, version >= 63); err != nil {
		return err
	}
	if version < 63 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 63`); err != nil {
			return fmt.Errorf("set schema version 63: %w", err)
		}
	}
	return nil
}

// installFileReferenceInvalidationTrigger creates and validates the config-change trigger.
func installFileReferenceInvalidationTrigger(ctx context.Context, tx *sql.Tx, required bool) error {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master
		WHERE type = 'trigger' AND name = 'file_references_invalidate_on_config_change'`).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		if required {
			return fmt.Errorf("missing file reference invalidation trigger")
		}
		if _, err := tx.ExecContext(ctx, fileReferencesInvalidateOnConfigChange); err != nil {
			return fmt.Errorf("create file reference invalidation trigger: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect file reference invalidation trigger: %w", err)
	}
	if normalizeSchema(definition) != normalizeSchema(fileReferencesInvalidateOnConfigChange) {
		return fmt.Errorf("incompatible file reference invalidation trigger")
	}
	return nil
}
