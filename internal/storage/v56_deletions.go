// This file adds the version 56 schema step: the tables of the chat deletion
// job. A job lists the chats the user asked to delete; each chat is one item
// that is pending until it is removed. Because the list is stored, a deletion
// that was cut short (a crash, a restart) carries on where it stopped.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV56 creates deletion_jobs and deletion_items. It is safe to repeat.
func migrateV56(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 56 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS deletion_jobs (
 id TEXT PRIMARY KEY CHECK(length(id) = 32),
 created_at TEXT NOT NULL
)`,
		`CREATE TABLE IF NOT EXISTS deletion_items (
 job_id TEXT NOT NULL REFERENCES deletion_jobs(id) ON DELETE CASCADE,
 conversation_id TEXT NOT NULL CHECK(length(conversation_id) <= 128),
 state TEXT NOT NULL CHECK(state IN ('pending', 'done', 'failed', 'cancelled')),
 error TEXT NOT NULL DEFAULT '' CHECK(length(error) <= 500),
 PRIMARY KEY (job_id, conversation_id)
)`,
		`CREATE INDEX IF NOT EXISTS deletion_items_pending ON deletion_items(state, conversation_id)`,
		`PRAGMA user_version = 56`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 56: %w", err)
		}
	}
	return nil
}
