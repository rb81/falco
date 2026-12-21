// This migration records who added each Library file and adds the queue of
// deletions the agent asked for.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV72 adds library_files.author ('user' or 'agent'; every existing file
// is the user's) and library_delete_requests, where the agent's request to
// delete a file it did not author waits for the user's decision.
func migrateV72(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 72 {
		return nil
	}
	// Like the other migrations, this is safe to repeat: a database whose
	// version was rewound may already have the column.
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('library_files') WHERE name = 'author'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 72: %w", err)
	}
	if has == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE library_files ADD COLUMN author TEXT NOT NULL DEFAULT 'user' CHECK(author IN ('user', 'agent'))`); err != nil {
			return fmt.Errorf("migrate to version 72: %w", err)
		}
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS library_delete_requests (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 file_id TEXT NOT NULL CHECK(length(file_id) BETWEEN 8 AND 64),
 file_name TEXT NOT NULL CHECK(length(CAST(file_name AS BLOB)) <= 255),
 status TEXT NOT NULL CHECK(status IN ('pending', 'approved', 'rejected')),
 created_at TEXT NOT NULL,
 decided_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS library_delete_requests_status ON library_delete_requests(status)`,
		`PRAGMA user_version = 72`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 72: %w", err)
		}
	}
	return nil
}
