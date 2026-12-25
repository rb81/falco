// This migration adds web reading: the per-instance grants that say which
// addresses the agent may read through a reading plugin, and the pending
// requests that wait for the owner's decision. It also widens the plugins
// table's adapter list to accept the reading adapter; that rebuild runs
// earlier, in upgradePluginsReadingAdapter, because the application schema is
// validated before this migration runs.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migrateV82 creates the reading grants and requests tables.
func migrateV82(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 82 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS reading_grants (
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			scope TEXT NOT NULL CHECK(scope IN ('host', 'page')),
			scheme TEXT NOT NULL CHECK(scheme IN ('http', 'https')),
			host TEXT NOT NULL CHECK(length(host) BETWEEN 1 AND 255),
			port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535),
			path TEXT NOT NULL DEFAULT '' CHECK(length(path) <= 8192),
			query TEXT NOT NULL DEFAULT '' CHECK(length(query) <= 8192),
			created_at TEXT NOT NULL,
			PRIMARY KEY (instance_id, scope, scheme, host, port, path, query)
		)`,
		`CREATE TABLE IF NOT EXISTS reading_requests (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			url TEXT NOT NULL CHECK(length(url) <= 8192),
			scheme TEXT NOT NULL CHECK(scheme IN ('http', 'https')),
			host TEXT NOT NULL CHECK(length(host) BETWEEN 1 AND 255),
			port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535),
			path TEXT NOT NULL DEFAULT '' CHECK(length(path) <= 8192),
			query TEXT NOT NULL DEFAULT '' CHECK(length(query) <= 8192),
			status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending', 'approved', 'rejected')),
			created_at TEXT NOT NULL,
			decided_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS reading_requests_pending
			ON reading_requests(instance_id, url) WHERE status = 'pending'`,
		`PRAGMA user_version = 82`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 82: %w", err)
		}
	}
	return nil
}

// upgradePluginsReadingAdapter rebuilds a plugins table that still lists the
// adapters from before the reading adapter existed, so it accepts reading
// plugins. SQLite cannot change a CHECK constraint in place, so rows are
// copied, the table is recreated and data is restored inside the migration
// transaction. It runs before the application schema is validated, next to
// upgradePluginsAdapters; the immutability triggers are recreated at the end
// of the migration like after every plugins rebuild.
func upgradePluginsReadingAdapter(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 10 {
		return nil // a fresh database creates the current definition below
	}
	var want string
	for _, t := range applicationTables {
		if t.name == "plugins" {
			want = t.sql
		}
	}
	var def sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'plugins'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect plugins table: %w", err)
	}
	previous := strings.Replace(want, currentAdapterCheck, previousAdapterCheck, 1)
	if !def.Valid || normalizeSchema(def.String) != normalizeSchema(previous) {
		return nil // already current, or older (handled by upgradePluginsAdapters)
	}
	for _, stmt := range []string{
		`PRAGMA defer_foreign_keys = ON`,
		`CREATE TEMP TABLE plugins_backup AS SELECT * FROM plugins`,
		`DROP TABLE plugins`,
		want,
		`INSERT INTO plugins SELECT * FROM plugins_backup`,
		`DROP TABLE plugins_backup`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild plugins table for the reading adapter: %w", err)
		}
	}
	return nil
}
