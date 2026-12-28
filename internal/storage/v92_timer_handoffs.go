// This migration makes scheduled send outcomes independent of conversation
// retention and repairs timer ID allocation from surviving occurrence records.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const timerOutcomesIndependentDDL = `CREATE TABLE timer_outcomes (
	timer_id INTEGER NOT NULL,
	run_at TEXT NOT NULL,
	outcome TEXT NOT NULL CHECK(outcome IN ('sent','held','failed','uncertain','missed')),
	message_id INTEGER NOT NULL DEFAULT 0,
	delivered INTEGER NOT NULL DEFAULT 0 CHECK(delivered IN (0,1)),
	PRIMARY KEY(timer_id, run_at)
)`

// migrateV92 preserves existing handoffs and makes new ones independent of
// their source chat. It also floors the timer sequence using known history.
func migrateV92(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 92 {
		return nil
	}
	var definition string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='timer_outcomes'`).Scan(&definition); err != nil {
		return fmt.Errorf("migrate to version 92: inspect handoffs: %w", err)
	}
	if normalizeSchema(definition) == normalizeSchema(timerOutcomesDDL) {
		for _, stmt := range []string{
			`ALTER TABLE timer_outcomes RENAME TO timer_outcomes_v59`,
			timerOutcomesIndependentDDL,
			`INSERT INTO timer_outcomes(timer_id,run_at,outcome,message_id,delivered)
				SELECT timer_id,run_at,outcome,message_id,delivered FROM timer_outcomes_v59`,
			`DROP TABLE timer_outcomes_v59`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate to version 92: rebuild handoffs: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS timer_outcomes_pending
		ON timer_outcomes(timer_id, run_at) WHERE delivered = 0`); err != nil {
		return fmt.Errorf("migrate to version 92: index pending handoffs: %w", err)
	}
	if err := repairTimerSequence(ctx, tx); err != nil {
		return fmt.Errorf("migrate to version 92: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 92`); err != nil {
		return fmt.Errorf("migrate to version 92: %w", err)
	}
	return nil
}

// repairTimerSequence recovers the highest known timer ID. A deleted timer's
// send can retain its idempotency key even after its foreign key is cleared.
func repairTimerSequence(ctx context.Context, tx *sql.Tx) error {
	var highWater int64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(
		COALESCE((SELECT MAX(id) FROM timers), 0),
		COALESCE((SELECT MAX(timer_id) FROM timer_outcomes), 0))`).Scan(&highWater); err != nil {
		return fmt.Errorf("read known timer IDs: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT idempotency_key FROM channel_messages
		WHERE direction='out' AND idempotency_key GLOB 'timer-*'`)
	if err != nil {
		return fmt.Errorf("read timer send history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return fmt.Errorf("scan timer send history: %w", err)
		}
		idText, stamp, ok := strings.Cut(strings.TrimPrefix(key, "timer-"), "-")
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(idText, 10, 64)
		if err != nil || id <= highWater || strconv.FormatInt(id, 10) != idText {
			continue
		}
		at, err := time.Parse(time.RFC3339, stamp)
		if err == nil && at.UTC().Format(time.RFC3339) == stamp {
			highWater = id
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read timer send history: %w", err)
	}
	return raiseTimerSequence(ctx, tx, highWater)
}
