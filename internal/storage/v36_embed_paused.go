// This file adds the version 36 schema step: a paused flag on the embedding
// settings, so indexing can be stopped and resumed without losing anything.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV36 adds the paused flag, off by default. It is safe to repeat.
func migrateV36(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 36 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('embed_settings') WHERE name = 'paused'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 36: %w", err)
	}
	stmts := []string{"PRAGMA user_version = 36"}
	if has == 0 {
		stmts = append([]string{`ALTER TABLE embed_settings ADD COLUMN paused INTEGER NOT NULL DEFAULT 0 CHECK(paused IN (0, 1))`}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 36: %w", err)
		}
	}
	return nil
}
