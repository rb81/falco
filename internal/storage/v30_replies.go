// This file adds the version 30 schema: which received message an outgoing
// message answers (so replies keep their conversation), and which inbox
// messages are events (plugin-triggered work, not something the user typed).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// addColumn adds a column unless the table already has it.
func addColumn(ctx context.Context, tx *sql.Tx, table, column, definition string) error {
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&have); err != nil {
		return err
	}
	if have > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+definition)
	return err
}

// migrateV30 adds channel_messages.reply_to (0 means not a reply) and
// inbox_messages.event (1 for an event). Existing rows get 0, and the step
// can be repeated safely.
func migrateV30(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 30 {
		return nil
	}
	if err := addColumn(ctx, tx, "channel_messages", "reply_to", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate to version 30: %w", err)
	}
	if err := addColumn(ctx, tx, "inbox_messages", "event", "INTEGER NOT NULL DEFAULT 0 CHECK(event IN (0, 1))"); err != nil {
		return fmt.Errorf("migrate to version 30: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 30"); err != nil {
		return fmt.Errorf("migrate to version 30: %w", err)
	}
	return nil
}
