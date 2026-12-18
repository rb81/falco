// This migration keeps new attachment originals apart from model copies.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// attachmentOriginalsTable holds originals separately from historical model copies.
var attachmentOriginalsTable = auxiliaryTable{"attachment_originals", `CREATE TABLE attachment_originals (
 attachment_id TEXT PRIMARY KEY NOT NULL REFERENCES attachments(id) ON DELETE CASCADE,
 mime TEXT NOT NULL,
 data BLOB NOT NULL CHECK(typeof(data) = 'blob' AND length(data) > 0)
)`}

// migrateV49 adds original storage without claiming historical copies are original.
func migrateV49(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{attachmentOriginalsTable}, version >= 49); err != nil {
		return fmt.Errorf("migrate to version 49: %w", err)
	}
	if version >= 49 {
		return nil
	}
	for _, stmt := range []string{
		`PRAGMA user_version = 49`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 49: %w", err)
		}
	}
	return nil
}
