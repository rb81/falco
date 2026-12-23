// This migration adds task-native recurrence and reminders to To-dos: a
// recurrence rule (daily, weekly or monthly) that spawns the next occurrence
// when a task is completed, and a remind-before offset in minutes whose nudge
// fires once, independent of any conversation. Existing tasks get no
// recurrence and no reminder.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV77 adds todo_tasks.recurrence, todo_tasks.remind_before (minutes
// before the due time, 0 means no reminder) and todo_tasks.reminder_sent (the
// one-shot nudge flag). All three are safe to repeat on a rewound version.
func migrateV77(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 77 {
		return nil
	}
	for _, col := range []struct{ name, ddl string }{
		{"recurrence", `ALTER TABLE todo_tasks ADD COLUMN recurrence TEXT NOT NULL DEFAULT '' CHECK(recurrence IN ('', 'daily', 'weekly', 'monthly'))`},
		{"remind_before", `ALTER TABLE todo_tasks ADD COLUMN remind_before INTEGER NOT NULL DEFAULT 0 CHECK(remind_before >= 0 AND remind_before <= 525600)`},
		{"reminder_sent", `ALTER TABLE todo_tasks ADD COLUMN reminder_sent INTEGER NOT NULL DEFAULT 0 CHECK(reminder_sent IN (0, 1))`},
	} {
		var has int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('todo_tasks') WHERE name = ?`, col.name).Scan(&has); err != nil {
			return fmt.Errorf("migrate to version 77: %w", err)
		}
		if has == 0 {
			if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
				return fmt.Errorf("migrate to version 77: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 77`); err != nil {
		return fmt.Errorf("migrate to version 77: %w", err)
	}
	return nil
}
