// This migration adds plugin_origins: where each installed plugin version
// came from — bundled (ships inside the binary), registry (installed from
// the official plugin store) or user (added by the user). The settings page
// labels the source with it; built_in stays the coarser official class the
// origin checks use. It is a side table rather than a column on plugins
// because the schema validation requires the plugins table to match its
// declared definition exactly, and the table-rebuild migrations copy rows
// with SELECT *.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var pluginOriginTables = []auxiliaryTable{
	{"plugin_origins", `CREATE TABLE plugin_origins (
 plugin_id TEXT NOT NULL,
 version TEXT NOT NULL,
 origin TEXT NOT NULL CHECK(origin IN ('bundled', 'registry', 'user')),
 PRIMARY KEY (plugin_id, version),
 FOREIGN KEY (plugin_id, version) REFERENCES plugins(id, version) ON DELETE CASCADE
)`},
}

// migrateV97 creates the plugin origins table and backfills it. A registry
// install always follows a download, which leaves a row in
// plugin_store_packages for the same id and version, so existing rows are
// classified by that match; matching on version too keeps a bundled row
// bundled when only a newer registry version of the same plugin was
// downloaded. Everything else official is bundled.
func migrateV97(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, pluginOriginTables, version >= 97); err != nil {
		return fmt.Errorf("install plugin origins: %w", err)
	}
	if version < 97 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_origins(plugin_id, version, origin)
			SELECT id, version, CASE
				WHEN built_in = 0 THEN 'user'
				WHEN EXISTS (SELECT 1 FROM plugin_store_packages sp
					WHERE sp.plugin_id = plugins.id AND sp.version = plugins.version) THEN 'registry'
				ELSE 'bundled'
			END FROM plugins`); err != nil {
			return fmt.Errorf("backfill plugin origins: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 97`); err != nil {
			return fmt.Errorf("set schema version 97: %w", err)
		}
	}
	return nil
}
