// This file adds the version 40 schema step: the plugin record store. A record
// belongs to one plugin instance, one collection and (optionally) one
// workspace. The whole record is kept as JSON so the plugin can read it back;
// content fields are additionally chunked into the content store by the
// records package, and that copy is a rebuildable search index.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV40 creates the plugin_records table. It is safe to repeat.
func migrateV40(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 40 {
		return nil
	}
	for _, stmt := range []string{
		// Deleting an instance deletes its records. workspace_id is NULL for
		// records made outside any workspace; the same id may exist once per
		// workspace, which the unique index below enforces.
		`CREATE TABLE IF NOT EXISTS plugin_records (
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 collection TEXT NOT NULL CHECK(length(collection) BETWEEN 1 AND 64),
 id TEXT NOT NULL CHECK(length(CAST(id AS BLOB)) BETWEEN 1 AND 256),
 workspace_id TEXT CHECK(workspace_id IS NULL OR length(CAST(workspace_id AS BLOB)) BETWEEN 1 AND 128),
 data TEXT NOT NULL CHECK(json_valid(data)),
 bytes INTEGER NOT NULL CHECK(bytes >= 0),
 updated_at TEXT NOT NULL
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS plugin_records_key ON plugin_records(instance_id, collection, id, ifnull(workspace_id, ''))`,
		`CREATE INDEX IF NOT EXISTS plugin_records_workspace ON plugin_records(workspace_id)`,
		"PRAGMA user_version = 40",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 40: %w", err)
		}
	}
	return nil
}
