// This migration adds a durable handoff for scheduled action outcomes.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const timerOutcomesDDL = `CREATE TABLE timer_outcomes (
	timer_id INTEGER NOT NULL,
	run_at TEXT NOT NULL,
	conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
	outcome TEXT NOT NULL CHECK(outcome IN ('sent','held','failed','uncertain','missed')),
	message_id INTEGER NOT NULL DEFAULT 0,
	delivered INTEGER NOT NULL DEFAULT 0 CHECK(delivered IN (0,1)),
	PRIMARY KEY(timer_id, run_at)
)`

// migrateV59 adds the atomic outcome handoff without changing existing timers.
func migrateV59(ctx context.Context, tx *sql.Tx, version int) error {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='timer_outcomes'`).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) && version < 59 {
		if _, err := tx.ExecContext(ctx, timerOutcomesDDL); err != nil {
			return fmt.Errorf("create timer outcome handoff: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect timer outcome handoff: %w", err)
	} else {
		normalize := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "")) }
		if normalize(definition) != normalize(timerOutcomesDDL) {
			return errors.New("invalid timer outcome handoff")
		}
	}
	if version < 59 {
		_, err = tx.ExecContext(ctx, `PRAGMA user_version = 59`)
		return err
	}
	return nil
}
