// This migration adds the record of events the calendar integration created,
// which the ownership check consults when a server reply names no ORGANIZER.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV78 creates calendar_created_events: the event ids the calendar
// adapter created, per instance, removed with the instance. A server reply
// that names no organizer leaves ownership unverifiable, and this record is
// the proof that the integration itself created the event.
func migrateV78(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 78 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS calendar_created_events (
			instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
			event_id TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (instance_id, event_id)
		)`,
		`PRAGMA user_version = 78`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 78: %w", err)
		}
	}
	return nil
}
