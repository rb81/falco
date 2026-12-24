// This migration adds the tables behind To-dos: personal groups of tasks
// with owner labels, status, priority, due times, prerequisites and an
// explicit order. To-dos are core data with no adapter or plugin behind them.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV76 creates the To-do tables:
//   - todo_groups: one row per named task group;
//   - todo_tasks: one row per task, tied to its group and removed with it;
//   - todo_task_deps: same-group prerequisites (task_id depends on depends_on).
//
// Statuses and priorities are checked in the schema; overdue is derived at
// read time and never stored. archived is a reversible flag; permanent
// deletion (DeleteGroup/DeleteTask in internal/todos) removes rows through
// these same cascades.
func migrateV76(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 76 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS todo_groups (
			id TEXT PRIMARY KEY CHECK(length(id) = 32),
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL,
			archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0, 1)),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS todo_groups_order ON todo_groups(archived, sort_order, created_at, id)`,
		`CREATE TABLE IF NOT EXISTS todo_tasks (
			id TEXT PRIMARY KEY CHECK(length(id) = 32),
			group_id TEXT NOT NULL REFERENCES todo_groups(id) ON DELETE CASCADE,
			title TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			owner TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open', 'in_progress', 'completed', 'cancelled')),
			priority TEXT NOT NULL DEFAULT 'normal' CHECK(priority IN ('low', 'normal', 'high')),
			due_at TEXT NOT NULL DEFAULT '',
			due_zone TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL,
			archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0, 1)),
			completed_at TEXT NOT NULL DEFAULT '',
			cancelled_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS todo_tasks_group ON todo_tasks(group_id, archived, sort_order, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS todo_tasks_due ON todo_tasks(due_at)`,
		`CREATE TABLE IF NOT EXISTS todo_task_deps (
			task_id TEXT NOT NULL REFERENCES todo_tasks(id) ON DELETE CASCADE,
			depends_on TEXT NOT NULL REFERENCES todo_tasks(id) ON DELETE CASCADE,
			PRIMARY KEY (task_id, depends_on),
			CHECK (task_id <> depends_on)
		)`,
		`CREATE INDEX IF NOT EXISTS todo_task_deps_on ON todo_task_deps(depends_on)`,
		`PRAGMA user_version = 76`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 76: %w", err)
		}
	}
	return nil
}
