// This file adds the version 28 schema: the input types (text, image, audio)
// a worker model preset can take, kept next to its other extra settings.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV28 adds the inputs column to worker_model_extras. Existing presets
// get ["text"], which is what every preset accepted before. The step can be
// repeated safely.
func migrateV28(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 28 {
		return nil
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('worker_model_extras') WHERE name = 'inputs_json'`).Scan(&have); err != nil {
		return fmt.Errorf("migrate to version 28: %w", err)
	}
	if have == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE worker_model_extras
 ADD COLUMN inputs_json TEXT NOT NULL DEFAULT '["text"]'`); err != nil {
			return fmt.Errorf("migrate to version 28: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 28"); err != nil {
		return fmt.Errorf("migrate to version 28: %w", err)
	}
	return nil
}
