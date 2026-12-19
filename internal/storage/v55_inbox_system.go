// This file adds the version 55 schema step: a flag on inbox messages that
// marks notes Falco wrote itself (timer reminders, autopilot continuations).
// They are delivered like owner messages, but they are not the owner speaking,
// so the memory trust rule must not treat them as a fresh owner message.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV55 adds inbox_messages.system. It is safe to repeat.
func migrateV55(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 55 {
		return nil
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('inbox_messages') WHERE name = 'system'`).Scan(&have); err != nil {
		return fmt.Errorf("check inbox system flag: %w", err)
	}
	if have == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE inbox_messages ADD COLUMN system INTEGER NOT NULL DEFAULT 0 CHECK(system IN (0, 1))`); err != nil {
			return fmt.Errorf("add inbox system flag: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 55`); err != nil {
		return fmt.Errorf("set schema version 55: %w", err)
	}
	return nil
}
