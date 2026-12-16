// This file adds the version 26 schema for plugins that users add themselves:
// the files a plugin carries besides its main source (a voice plugin's browser
// module) and an append-only record of installs and removals.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// pluginFilesTables holds the extra files of a plugin version, checked against
// their SHA-256 when stored, and the plugin event log. The log has no foreign
// key and cannot be changed or deleted, so removing a plugin never erases the
// record that it was installed.
var pluginFilesTables = []auxiliaryTable{
	{"plugin_files", `CREATE TABLE plugin_files (
 plugin_id TEXT NOT NULL CHECK(length(plugin_id) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(length(version) BETWEEN 1 AND 128),
 name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 64),
 sha256 BLOB NOT NULL CHECK(typeof(sha256) = 'blob' AND length(sha256) = 32),
 content BLOB NOT NULL CHECK(typeof(content) = 'blob' AND length(content) <= 4194304),
 PRIMARY KEY(plugin_id, version, name)
)`},
	{"plugin_events", `CREATE TABLE plugin_events (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 at TEXT NOT NULL,
 plugin_id TEXT NOT NULL CHECK(length(plugin_id) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(length(version) <= 128),
 digest BLOB CHECK(digest IS NULL OR length(digest) = 32),
 action TEXT NOT NULL CHECK(action IN ('installed', 'removed')),
 origin TEXT NOT NULL CHECK(origin IN ('official', 'third_party')),
 detail TEXT NOT NULL DEFAULT '' CHECK(length(detail) <= 1024)
)`},
}

// migrateV26 adds the plugin file and event tables. Existing data is not
// touched, and the step can be repeated safely.
func migrateV26(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, pluginFilesTables, version >= 26); err != nil {
		return fmt.Errorf("migrate to version 26: %w", err)
	}
	for _, ddl := range []string{
		`CREATE TRIGGER IF NOT EXISTS plugin_events_no_update BEFORE UPDATE ON plugin_events
		 BEGIN SELECT RAISE(ABORT, 'the plugin event log is append-only'); END`,
		`CREATE TRIGGER IF NOT EXISTS plugin_events_no_delete BEFORE DELETE ON plugin_events
		 BEGIN SELECT RAISE(ABORT, 'the plugin event log is append-only'); END`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 26: %w", err)
		}
	}
	if version >= 26 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 26"); err != nil {
		return fmt.Errorf("migrate to version 26: %w", err)
	}
	return nil
}
