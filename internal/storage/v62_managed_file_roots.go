// This migration stores durable root identifiers for the managed-local files backend.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var managedFileRootTables = []auxiliaryTable{
	{"managed_file_roots", `CREATE TABLE managed_file_roots (
 instance_id TEXT PRIMARY KEY NOT NULL CHECK(length(CAST(instance_id AS BLOB)) BETWEEN 1 AND 128),
 root_id TEXT NOT NULL UNIQUE CHECK(length(root_id) = 32 AND root_id NOT GLOB '*[^0-9a-f]*'),
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer')
)`},
}

// migrateV62 installs durable root mappings that intentionally outlive plugin instances.
func migrateV62(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 63 {
		return nil
	}
	if current, err := tableMatches(ctx, tx, managedFileRootLifecycleTables[0]); err == nil && current {
		return nil
	}
	if err := installTableGroup(ctx, tx, managedFileRootTables, version >= 62); err != nil {
		return fmt.Errorf("install managed file roots: %w", err)
	}
	if version < 62 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 62`); err != nil {
			return fmt.Errorf("set schema version 62: %w", err)
		}
	}
	return nil
}
