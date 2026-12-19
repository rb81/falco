// This migration adds cards: small widgets shown in the chat. A card is a
// snapshot (the template text and its data JSON) kept with its conversation,
// plus the saved templates the chat agent writes itself. See docs/cards.md.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV52 adds the cards and agent_card_templates tables. The step can be
// repeated safely and touches no existing data.
func migrateV52(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 52 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS cards (
 id TEXT PRIMARY KEY CHECK(length(id) = 32),
 conversation_id TEXT NOT NULL,
 worker_id TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL CHECK(length(source) BETWEEN 1 AND 128),
 template TEXT NOT NULL DEFAULT '',
 label TEXT NOT NULL DEFAULT '' CHECK(length(CAST(label AS BLOB)) <= 512),
 html TEXT NOT NULL CHECK(length(CAST(html AS BLOB)) <= 65536),
 height INTEGER NOT NULL CHECK(height BETWEEN 40 AND 1600),
 data TEXT NOT NULL CHECK(length(CAST(data AS BLOB)) <= 131072),
 created_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS cards_conversation ON cards(conversation_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS agent_card_templates (
 name TEXT PRIMARY KEY CHECK(length(name) BETWEEN 1 AND 32),
 description TEXT NOT NULL DEFAULT '' CHECK(length(CAST(description AS BLOB)) <= 512),
 html TEXT NOT NULL CHECK(length(CAST(html AS BLOB)) <= 65536),
 height INTEGER NOT NULL CHECK(height BETWEEN 40 AND 1600),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
		`PRAGMA user_version = 52`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 52: %w", err)
		}
	}
	return nil
}
