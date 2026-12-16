// This file adds the version 30 schema: which received message an outgoing
// message answers, so replies keep their conversation.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV30 adds channel_messages.reply_to (0 means not a reply). Existing
// rows get 0, and the step can be repeated safely.
func migrateV30(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 30 {
		return nil
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('channel_messages') WHERE name = 'reply_to'`).Scan(&have); err != nil {
		return fmt.Errorf("migrate to version 30: %w", err)
	}
	if have == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE channel_messages ADD COLUMN reply_to INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate to version 30: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 30"); err != nil {
		return fmt.Errorf("migrate to version 30: %w", err)
	}
	return nil
}
