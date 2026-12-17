// This file adds the version 42 schema step: the Library's file table. A
// library file keeps its original bytes (for re-indexing and backup), its
// status and an optional workspace tag. The text of a file is not stored
// here: it lives in the content store as items of kind "library", which is a
// rebuildable search copy made from the original.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV42 creates the library_files table. It is safe to repeat.
func migrateV42(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 42 {
		return nil
	}
	for _, stmt := range []string{
		// hash is unique so the same bytes are stored once. workspace_id is NULL
		// for a global file; the Library moves or removes tagged files itself
		// when a workspace is deleted, so there is no foreign key to cascade.
		`CREATE TABLE IF NOT EXISTS library_files (
 id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 8 AND 64),
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) BETWEEN 1 AND 255),
 format TEXT NOT NULL DEFAULT '' CHECK(length(format) <= 16),
 size INTEGER NOT NULL CHECK(size >= 0),
 hash TEXT NOT NULL UNIQUE CHECK(length(hash) = 64),
 workspace_id TEXT CHECK(workspace_id IS NULL OR length(CAST(workspace_id AS BLOB)) BETWEEN 1 AND 128),
 status TEXT NOT NULL CHECK(status IN ('queued', 'converting', 'ready', 'failed')),
 reason TEXT NOT NULL DEFAULT '' CHECK(length(CAST(reason AS BLOB)) <= 500),
 units INTEGER NOT NULL DEFAULT 0 CHECK(units >= 0),
 text_bytes INTEGER NOT NULL DEFAULT 0 CHECK(text_bytes >= 0),
 truncated INTEGER NOT NULL DEFAULT 0 CHECK(truncated IN (0, 1)),
 data BLOB NOT NULL,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS library_files_status ON library_files(status, created_at)`,
		`CREATE INDEX IF NOT EXISTS library_files_workspace ON library_files(workspace_id)`,
		"PRAGMA user_version = 42",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 42: %w", err)
		}
	}
	return nil
}
