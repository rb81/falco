// This migration records Back Office chat provenance independently of whether
// the originating chat is still present.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV93 records provenance for chats whose origin is still known.
func migrateV93(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 93 {
		return nil
	}
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('conversations') WHERE name = 'automated_source'`).Scan(&present); err != nil {
		return fmt.Errorf("migrate to version 93: inspect conversations columns: %w", err)
	}
	if present == 0 {
		for _, stmt := range []string{
			`ALTER TABLE conversations ADD COLUMN automated_source TEXT NOT NULL DEFAULT ''
				CHECK(automated_source IN ('','back_office'))`,
			`UPDATE conversations SET automated_source='back_office' WHERE origin_chat_id IS NOT NULL`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate to version 93: record automated source: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 93`); err != nil {
		return fmt.Errorf("migrate to version 93: %w", err)
	}
	return nil
}
