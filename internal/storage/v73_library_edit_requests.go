// This migration lets the agent's Library requests carry an edit as well as a
// deletion.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV73 adds three columns to library_delete_requests: kind ('delete' or
// 'edit'; every existing request is a deletion), and for an edit the proposed
// new_name and the proposed text in content. The user's own file is never
// changed until they approve the request.
func migrateV73(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 73 {
		return nil
	}
	for _, col := range []struct{ name, ddl string }{
		{"kind", `ALTER TABLE library_delete_requests ADD COLUMN kind TEXT NOT NULL DEFAULT 'delete' CHECK(kind IN ('delete', 'edit'))`},
		{"new_name", `ALTER TABLE library_delete_requests ADD COLUMN new_name TEXT NOT NULL DEFAULT ''`},
		{"content", `ALTER TABLE library_delete_requests ADD COLUMN content BLOB`},
	} {
		var has int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('library_delete_requests') WHERE name = ?`, col.name).Scan(&has); err != nil {
			return fmt.Errorf("migrate to version 73: %w", err)
		}
		if has == 0 {
			if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
				return fmt.Errorf("migrate to version 73: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 73`); err != nil {
		return fmt.Errorf("migrate to version 73: %w", err)
	}
	return nil
}
