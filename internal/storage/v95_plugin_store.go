// This migration adds the plugin store tables: plugin_store_state records
// whether the user turned the official plugin store on and which terms version
// they accepted, and plugin_store_cache holds the cached registry listing.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var pluginStoreTables = []auxiliaryTable{
	{"plugin_store_state", `CREATE TABLE plugin_store_state (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 terms_version TEXT NOT NULL DEFAULT ''
)`},
	{"plugin_store_cache", `CREATE TABLE plugin_store_cache (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 index_data BLOB NOT NULL,
 etag TEXT NOT NULL DEFAULT '',
 fetched_at TEXT NOT NULL
)`},
}

// migrateV95 creates the plugin store tables. No row means the store is off
// and no listing is cached, so existing databases keep working unchanged.
func migrateV95(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, pluginStoreTables, version >= 95); err != nil {
		return fmt.Errorf("install plugin store: %w", err)
	}
	if version < 95 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 95`); err != nil {
			return fmt.Errorf("set schema version 95: %w", err)
		}
	}
	return nil
}
