// This migration adds the approval receipts: the immutable record of every
// approval decision (who asked, what was asked, what was decided, when), kept
// for later audits. Triggers refuse any update or delete, so a receipt cannot
// be rewritten after the fact.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV80 creates the approval_receipts table with its immutability
// triggers.
func migrateV80(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 80 {
		return nil
	}
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS approval_receipts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL CHECK(length(kind) BETWEEN 1 AND 32),
			source TEXT NOT NULL CHECK(length(source) BETWEEN 1 AND 128),
			summary TEXT NOT NULL CHECK(length(summary) <= 2000),
			requested_by TEXT NOT NULL CHECK(length(requested_by) BETWEEN 1 AND 64),
			decision TEXT NOT NULL CHECK(length(decision) BETWEEN 1 AND 32),
			decided_at TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '' CHECK(length(note) <= 2000)
		)`,
		`CREATE INDEX IF NOT EXISTS approval_receipts_kind ON approval_receipts(kind, id)`,
		`CREATE TRIGGER IF NOT EXISTS approval_receipts_no_update BEFORE UPDATE ON approval_receipts
		BEGIN SELECT RAISE(ABORT, 'approval receipts are immutable'); END`,
		`CREATE TRIGGER IF NOT EXISTS approval_receipts_no_delete BEFORE DELETE ON approval_receipts
		BEGIN SELECT RAISE(ABORT, 'approval receipts are immutable'); END`,
		`PRAGMA user_version = 80`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("migrate to version 80: %w", err)
		}
	}
	return nil
}
