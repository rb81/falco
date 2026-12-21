// This migration drops the tables of the retired managed-local file store.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV71 removes the managed-local root, binding and cleanup tables with
// their triggers and index. Earlier migrations still create them on the way up
// from an old database and never validate them afterwards.
func migrateV71(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 71 {
		for _, stmt := range []string{
			`DROP TRIGGER IF EXISTS managed_file_cleanup_only_detached`,
			`DROP TRIGGER IF EXISTS managed_file_bind_rejects_cleanup`,
			`DROP TRIGGER IF EXISTS managed_file_rebind_rejects_cleanup`,
			`DROP INDEX IF EXISTS managed_file_cleanup_queue`,
			`DROP TABLE IF EXISTS managed_file_cleanup_jobs`,
			`DROP TABLE IF EXISTS managed_file_root_bindings`,
			`DROP TABLE IF EXISTS managed_file_roots`,
			`DROP TABLE IF EXISTS managed_file_roots_v62`,
			`PRAGMA user_version = 71`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("drop managed file store (%s): %w", stmt, err)
			}
		}
	}
	return nil
}
