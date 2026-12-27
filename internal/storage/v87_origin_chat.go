// This migration adds conversations.origin_chat_id: the id of the working chat
// a user chat was opened from when the assistant sent its one message to the
// user (see docs/workspaces.md). The column references conversations itself
// and is cleared when the origin chat is deleted, so a surviving user chat
// never points at a chat that is gone. It is added only when missing, so
// re-running the migration on a rewound database is safe.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV87 adds the origin chat reference to conversations. A chat with no
// origin keeps NULL, like workspace_id does for a chat in no workspace.
func migrateV87(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 87 {
		return nil
	}
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('conversations') WHERE name = 'origin_chat_id'`).Scan(&present); err != nil {
		return fmt.Errorf("migrate to version 87: inspect conversations columns: %w", err)
	}
	if present == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE conversations ADD COLUMN origin_chat_id TEXT REFERENCES conversations(id) ON DELETE SET NULL`); err != nil {
			return fmt.Errorf("migrate to version 87: add origin_chat_id column: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 87`); err != nil {
		return fmt.Errorf("migrate to version 87: %w", err)
	}
	return nil
}
