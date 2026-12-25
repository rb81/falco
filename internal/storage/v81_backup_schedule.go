// This migration adds the backup schedule: the one row that says whether
// scheduled backups run, how often, how many archives are kept and when the
// last one ran. The passphrase for scheduled backups is deliberately not in
// the database — it lives in a separate owner-only file in the keys directory
// (see internal/backup), because an archive contains the database and would
// otherwise be able to decrypt itself.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV81 creates the backup_schedule table.
func migrateV81(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 81 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS backup_schedule (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0, 1)),
			interval TEXT NOT NULL DEFAULT 'daily' CHECK(interval IN ('daily', 'weekly')),
			retention INTEGER NOT NULL DEFAULT 7 CHECK(retention BETWEEN 1 AND 100),
			last_run TEXT NOT NULL DEFAULT ''
		)`,
		`PRAGMA user_version = 81`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 81: %w", err)
		}
	}
	return nil
}
