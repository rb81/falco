// This migration adds plugin_state: one optional row per plugin that records whether the user switched the plugin off.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var pluginStateTables = []auxiliaryTable{
	{"plugin_state", `CREATE TABLE plugin_state (
 plugin_id TEXT PRIMARY KEY NOT NULL,
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1))
)`},
}

// migrateV70 creates the plugin_state table. A plugin without a row is enabled,
// so existing databases keep working unchanged.
func migrateV70(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, pluginStateTables, version >= 70); err != nil {
		return fmt.Errorf("install plugin state: %w", err)
	}
	if version < 70 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 70`); err != nil {
			return fmt.Errorf("set schema version 70: %w", err)
		}
	}
	return nil
}
