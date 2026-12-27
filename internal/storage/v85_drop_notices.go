// This migration removes the system notification service added in version 84:
// the notices table and the channel_messages.notice_decision column are
// dropped, while timers.review_decision stays because the timer review flow
// still records its decisions there (see docs/timers.md).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV85 drops the notices table and the notice_decision column. Each is
// removed only when present, so re-running the migration on a rewound database
// that already lacks them is safe. No table references the notices table, so
// the drop fires no foreign key actions; the notice_decision column is plain
// text, so dropping it needs no table rebuild.
func migrateV85(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 85 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS notices`); err != nil {
		return fmt.Errorf("migrate to version 85: %w", err)
	}
	var present int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('channel_messages')
		WHERE name = 'notice_decision'`).Scan(&present)
	if err != nil {
		return fmt.Errorf("inspect channel_messages decision column: %w", err)
	}
	if present == 1 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE channel_messages DROP COLUMN notice_decision`); err != nil {
			return fmt.Errorf("migrate to version 85: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 85`); err != nil {
		return fmt.Errorf("migrate to version 85: %w", err)
	}
	return nil
}
