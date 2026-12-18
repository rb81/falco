// This file adds the version 48 schema step for per-workspace Library context.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV48 adds a context mode to each Library file/workspace link.
func migrateV48(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 48 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('library_file_workspaces')
		WHERE name = 'context_mode'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 48: %w", err)
	}
	if has == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE library_file_workspaces
			ADD COLUMN context_mode TEXT NOT NULL DEFAULT 'reference'
			CHECK(context_mode IN ('reference', 'full_text'))`); err != nil {
			return fmt.Errorf("migrate to version 48: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 48"); err != nil {
		return fmt.Errorf("migrate to version 48: %w", err)
	}
	return nil
}
