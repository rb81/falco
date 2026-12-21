// This migration lets the user override the automatic check of whether a
// calendar server sends invitations, for servers the check gets wrong.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV75 adds calendar_settings.server_sends_mode: "auto" (use the check),
// "yes" or "no" (the user's word).
func migrateV75(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 75 {
		return nil
	}
	// Older databases may be migrated again from an earlier version, so the
	// column is added only when it is missing.
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('calendar_settings') WHERE name = 'server_sends_mode'`).Scan(&have); err != nil {
		return fmt.Errorf("migrate to version 75: %w", err)
	}
	ddls := []string{`PRAGMA user_version = 75`}
	if have == 0 {
		ddls = append([]string{`ALTER TABLE calendar_settings ADD COLUMN server_sends_mode TEXT NOT NULL DEFAULT 'auto' CHECK(server_sends_mode IN ('auto', 'yes', 'no'))`}, ddls...)
	}
	for _, ddl := range ddls {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 75: %w", err)
		}
	}
	return nil
}
