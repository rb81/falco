// This migration adds the tables behind calendar invitations: per-calendar
// settings, the queue of actions held for contact approval, the cache of
// upcoming events and the log of remote changes.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV74 creates four tables, all tied to a calendar instance and removed
// with it:
//   - calendar_settings: invitation switch, optional mail account, refresh
//     interval and the last scheduling probe result;
//   - calendar_actions: invitation-bearing agent actions that are held, done
//     or ended, with the attendees that decide when a held one may run;
//   - calendar_event_cache: upcoming events as of the last refresh;
//   - calendar_changes: what the refresh noticed, and outcomes of held actions.
func migrateV74(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 74 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS calendar_settings (
			instance_id TEXT PRIMARY KEY REFERENCES plugin_instances(id) ON DELETE CASCADE,
			invite_enabled INTEGER NOT NULL DEFAULT 1 CHECK(invite_enabled IN (0, 1)),
			mail_instance_id TEXT NOT NULL DEFAULT '',
			refresh_seconds INTEGER NOT NULL DEFAULT 300 CHECK(refresh_seconds BETWEEN 60 AND 86400),
			server_sends INTEGER NOT NULL DEFAULT -1 CHECK(server_sends IN (-1, 0, 1)),
			organizer TEXT NOT NULL DEFAULT '',
			probed_at TEXT NOT NULL DEFAULT '',
			refreshed_at TEXT NOT NULL DEFAULT '',
			refresh_error TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS calendar_actions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			tool TEXT NOT NULL,
			args_json TEXT NOT NULL,
			event_key TEXT NOT NULL DEFAULT '',
			attendees_json TEXT NOT NULL DEFAULT '[]',
			state TEXT NOT NULL CHECK(state IN ('held', 'running', 'done', 'failed', 'uncertain', 'blocked', 'expired', 'superseded', 'stale')),
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			expires_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS calendar_actions_state ON calendar_actions(instance_id, state)`,
		`CREATE TABLE IF NOT EXISTS calendar_event_cache (
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			event_id TEXT NOT NULL,
			event_json TEXT NOT NULL,
			seen_at TEXT NOT NULL,
			PRIMARY KEY (instance_id, event_id)
		)`,
		`CREATE TABLE IF NOT EXISTS calendar_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			event_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS calendar_changes_instance ON calendar_changes(instance_id, id)`,
		`PRAGMA user_version = 74`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 74: %w", err)
		}
	}
	return nil
}
