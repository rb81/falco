// This migration added the system notification service: the notices table any
// core feature or plugin adapter could insert rows into, and the decision
// columns that record what the agent decided on the owner objects. Version 85
// removes the table and the message column again (see docs/storage.md).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV84 creates the notices table and adds the decision columns. Adding
// columns needs no table rebuild, so the foreign keys around timers and
// channel_messages are untouched. Like migrateV57, each column is added only
// when missing, so re-running the migration on a rewound database is safe.
func migrateV84(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 84 {
		return nil
	}
	for _, col := range []struct {
		table string
		name  string
		ddl   string
	}{
		{"timers", "review_decision", `ALTER TABLE timers ADD COLUMN review_decision TEXT NOT NULL DEFAULT ''`},
		{"channel_messages", "notice_decision", `ALTER TABLE channel_messages ADD COLUMN notice_decision TEXT NOT NULL DEFAULT ''`},
	} {
		var present, valid int
		err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (
			WHERE type = 'TEXT' AND "notnull" = 1 AND dflt_value = '''''')
			FROM pragma_table_info('`+col.table+`') WHERE name = '`+col.name+`'`).Scan(&present, &valid)
		if err != nil {
			return fmt.Errorf("inspect %s decision column: %w", col.table, err)
		}
		if present == 1 && valid == 1 {
			continue
		}
		if present != 0 {
			return fmt.Errorf("invalid %s.%s column", col.table, col.name)
		}
		if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
			return fmt.Errorf("migrate to version 84: %w", err)
		}
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS notices (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			owner_type TEXT NOT NULL CHECK(length(owner_type) BETWEEN 1 AND 32),
			owner_id TEXT NOT NULL CHECK(length(owner_id) BETWEEN 1 AND 128),
			chat_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL CHECK(length(title) <= 200),
			body TEXT NOT NULL CHECK(length(body) <= 2000),
			state TEXT NOT NULL DEFAULT 'unseen' CHECK(state IN ('unseen', 'seen')),
			expires_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			seen_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS notices_unseen ON notices(state, id)`,
		`PRAGMA user_version = 84`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 84: %w", err)
		}
	}
	return nil
}
