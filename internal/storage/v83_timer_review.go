// This migration widens the timers status list with "review": a timer that
// came due while Falco could not run it waits for the agent to run or discard
// it instead of being marked missed.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// timersBeforeReviewDDL is the timers table as migrateV19 created it and
// migrateV57 extended, before the review status existed. migrateV83 recognizes
// this exact definition before rebuilding it.
const timersBeforeReviewDDL = `CREATE TABLE timers (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 instance_id TEXT REFERENCES plugin_instances(id) ON DELETE CASCADE,
 conversation_id TEXT NOT NULL DEFAULT '',
 operation TEXT NOT NULL CHECK(length(operation) BETWEEN 1 AND 64),
 args_json TEXT NOT NULL CHECK(length(args_json) <= 65536),
 title TEXT NOT NULL CHECK(length(title) <= 200),
 run_at TEXT NOT NULL,
 every_seconds INTEGER NOT NULL DEFAULT 0 CHECK(every_seconds >= 0),
 status TEXT NOT NULL CHECK(status IN ('pending', 'running', 'done', 'failed', 'uncertain', 'missed', 'cancelled')),
 attempts INTEGER NOT NULL DEFAULT 0,
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 created_by TEXT NOT NULL CHECK(created_by IN ('agent', 'user')),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 local_time TEXT NOT NULL DEFAULT '',
 time_zone TEXT NOT NULL DEFAULT ''
)`

// timersReviewDDL is the timers table with the review status accepted.
const timersReviewDDL = `CREATE TABLE timers (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 instance_id TEXT REFERENCES plugin_instances(id) ON DELETE CASCADE,
 conversation_id TEXT NOT NULL DEFAULT '',
 operation TEXT NOT NULL CHECK(length(operation) BETWEEN 1 AND 64),
 args_json TEXT NOT NULL CHECK(length(args_json) <= 65536),
 title TEXT NOT NULL CHECK(length(title) <= 200),
 run_at TEXT NOT NULL,
 every_seconds INTEGER NOT NULL DEFAULT 0 CHECK(every_seconds >= 0),
 status TEXT NOT NULL CHECK(status IN ('pending', 'running', 'review', 'done', 'failed', 'uncertain', 'missed', 'cancelled')),
 attempts INTEGER NOT NULL DEFAULT 0,
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 created_by TEXT NOT NULL CHECK(created_by IN ('agent', 'user')),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 local_time TEXT NOT NULL DEFAULT '',
 time_zone TEXT NOT NULL DEFAULT ''
)`

// migrateV83 rebuilds the timers table so it accepts the review status, then
// records version 83.
func migrateV83(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 83 {
		return nil
	}
	var def sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'timers'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect timers table: %w", err)
	}
	switch {
	case def.Valid && strings.Contains(normalizeSchema(def.String), "'review'"):
		// Already accepts the review status, possibly with columns that later
		// migrations added.
	case def.Valid && normalizeSchema(def.String) == normalizeSchema(timersBeforeReviewDDL):
		if err := rebuildTimersTable(ctx, tx, timersReviewDDL); err != nil {
			return err
		}
	default:
		return errors.New("unrecognized timers table definition")
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 83`); err != nil {
		return fmt.Errorf("migrate to version 83: %w", err)
	}
	return nil
}

// rebuildTimersTable replaces the timers table with one created from ddl,
// keeping every row. SQLite cannot change a CHECK constraint in place, so the
// table is dropped and recreated; the drop fires the ON DELETE actions of the
// tables that reference timers (channel_timer_files cascades its rows away,
// channel_messages sets its timer link to NULL), so those rows are snapshotted
// first and restored after the rebuild, inside the same transaction. Only the
// columns the new table defines are copied back, so the helper also restores
// an older definition onto a database that has newer columns (a test rewind).
func rebuildTimersTable(ctx context.Context, tx *sql.Tx, ddl string) error {
	var highWater int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM sqlite_sequence WHERE name='timers'`).Scan(&highWater); err != nil {
		return fmt.Errorf("read timer sequence: %w", err)
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE rebuild_timer_files AS SELECT * FROM channel_timer_files`,
		`CREATE TEMP TABLE rebuild_timer_messages AS SELECT id, timer_id, timer_run_at FROM channel_messages WHERE timer_id IS NOT NULL`,
		`CREATE TEMP TABLE rebuild_timers AS SELECT * FROM timers`,
		`DROP TABLE timers`,
		ddl,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild timers table: %w", err)
		}
	}
	cols, err := tableColumns(ctx, tx, "timers")
	if err != nil {
		return err
	}
	list := strings.Join(cols, ", ")
	for _, stmt := range []string{
		`INSERT INTO timers (` + list + `) SELECT ` + list + ` FROM rebuild_timers`,
		`DROP TABLE rebuild_timers`,
		`CREATE INDEX IF NOT EXISTS timers_due ON timers(status, run_at)`,
		`INSERT INTO channel_timer_files SELECT * FROM rebuild_timer_files`,
		`DROP TABLE rebuild_timer_files`,
		`UPDATE channel_messages SET timer_id = (SELECT timer_id FROM rebuild_timer_messages b WHERE b.id = channel_messages.id),
			timer_run_at = (SELECT timer_run_at FROM rebuild_timer_messages b WHERE b.id = channel_messages.id)
			WHERE id IN (SELECT id FROM rebuild_timer_messages)`,
		`DROP TABLE rebuild_timer_messages`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild timers table: %w", err)
		}
	}
	return raiseTimerSequence(ctx, tx, highWater)
}

// raiseTimerSequence keeps the next allocated timer ID above a known used ID.
func raiseTimerSequence(ctx context.Context, tx *sql.Tx, highWater int64) error {
	if highWater <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq=? WHERE name='timers' AND seq < ?`, highWater, highWater); err != nil {
		return fmt.Errorf("raise timer sequence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name,seq)
		SELECT 'timers', ? WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name='timers')`, highWater); err != nil {
		return fmt.Errorf("restore timer sequence: %w", err)
	}
	return nil
}

// tableColumns returns the quoted column names of a table in definition
// order. The table name is always a constant from this package.
func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info('`+table+`') ORDER BY cid`)
	if err != nil {
		return nil, fmt.Errorf("inspect %s columns: %w", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("inspect %s columns: %w", table, err)
		}
		cols = append(cols, `"`+name+`"`)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inspect %s columns: %w", table, err)
	}
	return cols, nil
}
