// This migration adds plugin_store_packages: the zips the user downloaded
// from the official plugin store, kept per plugin id and version so a
// reinstall works offline and an uninstall can keep the package while a
// delete purges it.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var pluginStorePackageTables = []auxiliaryTable{
	{"plugin_store_packages", `CREATE TABLE plugin_store_packages (
 plugin_id TEXT NOT NULL,
 version TEXT NOT NULL,
 zip_data BLOB NOT NULL,
 zip_sha256 TEXT NOT NULL,
 fetched_at TEXT NOT NULL,
 PRIMARY KEY (plugin_id, version)
)`},
}

// migrateV96 creates the plugin store package cache. An empty table means
// nothing has been downloaded yet, so existing databases keep working.
func migrateV96(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, pluginStorePackageTables, version >= 96); err != nil {
		return fmt.Errorf("install plugin store packages: %w", err)
	}
	if version < 96 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 96`); err != nil {
			return fmt.Errorf("set schema version 96: %w", err)
		}
	}
	return nil
}
