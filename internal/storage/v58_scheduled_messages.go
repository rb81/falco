// This migration links outgoing messages to the timer occurrence that made them.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateV58 adds nullable occurrence references while preserving message history.
func migrateV58(ctx context.Context, tx *sql.Tx, version int) error {
	var present, valid int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (
		WHERE (name = 'timer_id' AND type = 'INTEGER' AND "notnull" = 0 AND dflt_value IS NULL)
		   OR (name = 'timer_run_at' AND type = 'TEXT' AND "notnull" = 0 AND dflt_value IS NULL))
		FROM pragma_table_info('channel_messages') WHERE name IN ('timer_id', 'timer_run_at')`).Scan(&present, &valid); err != nil {
		return fmt.Errorf("inspect message occurrence columns: %w", err)
	}
	if present != valid || present == 1 || (version >= 58 && present != 2) {
		return fmt.Errorf("invalid message occurrence columns")
	}
	if present == 2 {
		var fk int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_list('channel_messages')
			WHERE "table" = 'timers' AND "from" = 'timer_id' AND "to" = 'id' AND on_delete = 'SET NULL'`).Scan(&fk); err != nil {
			return fmt.Errorf("inspect message timer reference: %w", err)
		}
		if fk != 1 {
			return fmt.Errorf("invalid message timer reference")
		}
		const indexDDL = `CREATE UNIQUE INDEX channel_messages_timer_occurrence ON channel_messages(timer_id, timer_run_at) WHERE timer_id IS NOT NULL AND timer_run_at IS NOT NULL`
		var definition string
		err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'channel_messages_timer_occurrence'`).Scan(&definition)
		if err == sql.ErrNoRows && version < 58 {
			if _, err := tx.ExecContext(ctx, indexDDL); err != nil {
				return fmt.Errorf("index message occurrences: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("inspect message occurrence index: %w", err)
		} else {
			normalize := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "")) }
			if normalize(definition) != normalize(indexDDL) {
				return fmt.Errorf("invalid message occurrence index")
			}
		}
		if version < 58 {
			_, err := tx.ExecContext(ctx, `PRAGMA user_version = 58`)
			return err
		}
		return nil
	}
	for _, stmt := range []string{
		`ALTER TABLE channel_messages ADD COLUMN timer_id INTEGER REFERENCES timers(id) ON DELETE SET NULL`,
		`ALTER TABLE channel_messages ADD COLUMN timer_run_at TEXT`,
		`CREATE UNIQUE INDEX channel_messages_timer_occurrence ON channel_messages(timer_id, timer_run_at) WHERE timer_id IS NOT NULL AND timer_run_at IS NOT NULL`,
		`PRAGMA user_version = 58`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 58: %w", err)
		}
	}
	return nil
}
