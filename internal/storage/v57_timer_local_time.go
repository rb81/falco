// This migration preserves the local wall time and zone of scheduled timers.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV57 adds optional local-time metadata without changing legacy timers.
func migrateV57(ctx context.Context, tx *sql.Tx, version int) error {
	var present, valid int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (
		WHERE type = 'TEXT' AND "notnull" = 1 AND dflt_value = '''''')
		FROM pragma_table_info('timers') WHERE name IN ('local_time', 'time_zone')`).Scan(&present, &valid); err != nil {
		return fmt.Errorf("inspect timer local time columns: %w", err)
	}
	if present != valid || present == 1 || (version >= 57 && present != 2) {
		return fmt.Errorf("invalid timer local time columns")
	}
	if present == 2 {
		if version < 57 {
			_, err := tx.ExecContext(ctx, `PRAGMA user_version = 57`)
			return err
		}
		return nil
	}
	for _, stmt := range []string{
		`ALTER TABLE timers ADD COLUMN local_time TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE timers ADD COLUMN time_zone TEXT NOT NULL DEFAULT ''`,
		`PRAGMA user_version = 57`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 57: %w", err)
		}
	}
	return nil
}
