// This migration adds the Mailbox columns to the message log: archived_at
// marks a message the user filed away (archiving is organizational only — the
// message stays visible to the agent and searchable), and deleted_at marks a
// message moved to the Trash (it leaves the agent's sight, the listings and
// the search index until it is restored). Both are plain timestamps, null
// when unset. Each column is added only when missing and the indexes are
// created with IF NOT EXISTS, so re-running the migration on a rewound
// database is safe. See docs/channels.md.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV90 adds archived_at and deleted_at to channel_messages, with a
// partial index on each so the Archive and Trash box listings stay cheap.
func migrateV90(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 90 {
		return nil
	}
	for _, col := range []string{"archived_at", "deleted_at"} {
		var have int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('channel_messages') WHERE name = ?`, col).Scan(&have); err != nil {
			return fmt.Errorf("migrate to version 90: check column %s: %w", col, err)
		}
		if have == 0 {
			// The name comes from the fixed list above, never from a caller.
			if _, err := tx.ExecContext(ctx, `ALTER TABLE channel_messages ADD COLUMN `+col+` TEXT`); err != nil {
				return fmt.Errorf("migrate to version 90: add column %s: %w", col, err)
			}
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS channel_messages_archived ON channel_messages(archived_at, id) WHERE archived_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS channel_messages_trashed ON channel_messages(deleted_at, id) WHERE deleted_at IS NOT NULL`,
		`PRAGMA user_version = 90`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 90: %w", err)
		}
	}
	return nil
}
