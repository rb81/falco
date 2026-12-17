// This file adds the version 43 schema step: a Library file can belong to
// several workspaces. The single library_files.workspace_id column becomes
// rows in library_file_workspaces. A file with no rows is global, so "global
// plus workspaces" cannot be stored. The old column stays in the table (SQLite
// cannot drop a column that has a CHECK) but is emptied and never read again.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV43 creates library_file_workspaces and moves the existing tags into
// it without loss. It is safe to repeat.
func migrateV43(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 43 {
		return nil
	}
	for _, stmt := range []string{
		// Deleting a file or a workspace removes its tag rows. Workspace deletion
		// still decides the fate of files that would be left with no tag first.
		`CREATE TABLE IF NOT EXISTS library_file_workspaces (
 file_id TEXT NOT NULL REFERENCES library_files(id) ON DELETE CASCADE,
 workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 PRIMARY KEY (file_id, workspace_id)
) WITHOUT ROWID`,
		`CREATE INDEX IF NOT EXISTS library_file_workspaces_workspace ON library_file_workspaces(workspace_id, file_id)`,
		// Only tags that point at a workspace that exists are kept; a file whose
		// workspace is gone becomes global rather than being lost.
		`INSERT OR IGNORE INTO library_file_workspaces(file_id, workspace_id)
 SELECT f.id, f.workspace_id FROM library_files f JOIN workspaces w ON w.id = f.workspace_id WHERE f.workspace_id IS NOT NULL`,
		// Library text is no longer tagged: search scope reads the tag table, so a
		// tag change needs no re-indexing.
		`UPDATE content_items SET workspace = '' WHERE kind = 'library' AND workspace <> ''`,
		`DROP INDEX IF EXISTS library_files_workspace`,
		`UPDATE library_files SET workspace_id = NULL WHERE workspace_id IS NOT NULL`,
		"PRAGMA user_version = 43",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 43: %w", err)
		}
	}
	return nil
}
