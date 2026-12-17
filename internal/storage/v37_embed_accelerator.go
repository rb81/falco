// This file adds the version 37 schema step: the accelerator choice on the
// embedding settings (automatic, or CPU only).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV37 adds the accelerator column, "auto" by default. It is safe to repeat.
func migrateV37(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 37 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('embed_settings') WHERE name = 'accelerator'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 37: %w", err)
	}
	stmts := []string{"PRAGMA user_version = 37"}
	if has == 0 {
		stmts = append([]string{`ALTER TABLE embed_settings ADD COLUMN accelerator TEXT NOT NULL DEFAULT 'auto' CHECK(accelerator IN ('auto', 'cpu'))`}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 37: %w", err)
		}
	}
	return nil
}
