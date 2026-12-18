// This migration keeps immutable outgoing file snapshots beside their message.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV50 adds bounded attachment snapshots without changing historical mail.
func migrateV50(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 50 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS channel_message_files (
		message_id INTEGER NOT NULL REFERENCES channel_messages(id) ON DELETE CASCADE,
		position INTEGER NOT NULL CHECK(position >= 0 AND position < 8),
		data BLOB NOT NULL CHECK(length(data) <= 20971520),
		PRIMARY KEY(message_id, position)
	)`); err != nil {
		return fmt.Errorf("create outgoing file snapshots: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS channel_timer_files (
		timer_id INTEGER NOT NULL REFERENCES timers(id) ON DELETE CASCADE,
		position INTEGER NOT NULL CHECK(position >= 0 AND position < 8),
		data BLOB NOT NULL CHECK(length(data) <= 20971520),
		PRIMARY KEY(timer_id, position)
	)`); err != nil {
		return fmt.Errorf("create deferred file snapshots: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 50`); err != nil {
		return fmt.Errorf("set schema version 50: %w", err)
	}
	return nil
}
