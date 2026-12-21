// This migration stores durable cleanup jobs for detached managed-file roots.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var managedFileCleanupTables = []auxiliaryTable{
	{"managed_file_cleanup_jobs", `CREATE TABLE managed_file_cleanup_jobs (
 root_id TEXT PRIMARY KEY NOT NULL REFERENCES managed_file_roots(root_id) ON DELETE RESTRICT,
 phase INTEGER NOT NULL CHECK(phase IN (0, 1)),
 state TEXT NOT NULL CHECK(state IN ('pending', 'failed')),
 removed_entries INTEGER NOT NULL CHECK(typeof(removed_entries) = 'integer' AND removed_entries >= 0),
 last_error TEXT NOT NULL CHECK(last_error IN ('', 'conflict', 'invalid', 'io', 'limit', 'not_found', 'unsupported', 'unsafe')),
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer'),
 updated_at INTEGER NOT NULL CHECK(typeof(updated_at) = 'integer')
)`},
}

const managedFileCleanupIndex = `CREATE INDEX managed_file_cleanup_queue
 ON managed_file_cleanup_jobs(state, updated_at, root_id)`

var managedFileCleanupTriggers = []string{
	`CREATE TRIGGER managed_file_cleanup_only_detached
BEFORE INSERT ON managed_file_cleanup_jobs
WHEN EXISTS (SELECT 1 FROM managed_file_root_bindings WHERE root_id = NEW.root_id)
BEGIN
 SELECT RAISE(ABORT, 'managed file cleanup requires a detached root');
END`,
	`CREATE TRIGGER managed_file_bind_rejects_cleanup
BEFORE INSERT ON managed_file_root_bindings
WHEN EXISTS (SELECT 1 FROM managed_file_cleanup_jobs WHERE root_id = NEW.root_id)
BEGIN
 SELECT RAISE(ABORT, 'managed file root has a cleanup job');
END`,
	`CREATE TRIGGER managed_file_rebind_rejects_cleanup
BEFORE UPDATE OF root_id ON managed_file_root_bindings
WHEN EXISTS (SELECT 1 FROM managed_file_cleanup_jobs WHERE root_id = NEW.root_id)
BEGIN
 SELECT RAISE(ABORT, 'managed file root has a cleanup job');
END`,
}

// migrateV65 installs durable cleanup jobs and prevents roots from being both bound and queued.
func migrateV65(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 65 {
		return nil
	}
	if err := installTableGroup(ctx, tx, managedFileCleanupTables, version >= 65); err != nil {
		return fmt.Errorf("install managed file cleanup jobs: %w", err)
	}
	if err := installManagedFileCleanupIndex(ctx, tx, version >= 65); err != nil {
		return err
	}
	for _, trigger := range managedFileCleanupTriggers {
		if err := installValidatedTrigger(ctx, tx, trigger, version >= 65); err != nil {
			return err
		}
	}
	if version < 65 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 65`); err != nil {
			return fmt.Errorf("set schema version 65: %w", err)
		}
	}
	return nil
}

// installManagedFileCleanupIndex creates and validates the cleanup queue index.
func installManagedFileCleanupIndex(ctx context.Context, tx *sql.Tx, required bool) error {
	var actual string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'managed_file_cleanup_queue'`).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		if required {
			return fmt.Errorf("missing managed file cleanup index")
		}
		if _, err := tx.ExecContext(ctx, managedFileCleanupIndex); err != nil {
			return fmt.Errorf("create managed file cleanup index: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect managed file cleanup index: %w", err)
	}
	if normalizeSchema(actual) != normalizeSchema(managedFileCleanupIndex) {
		return fmt.Errorf("incompatible managed file cleanup index")
	}
	return nil
}
