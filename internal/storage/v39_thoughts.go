// This file adds the version 39 schema step: the chat agent's stored thoughts
// (the reasoning text a model returns with a reply) and the one-row switch that
// says whether they are shown. Thoughts live in their own table so they can
// never reach the model, the search index, summaries or embeddings.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV39 creates the agent_thoughts and thought_prefs tables. It is safe to repeat.
func migrateV39(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 39 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS agent_thoughts (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 conversation_id TEXT NOT NULL,
 turn_id INTEGER NOT NULL,
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) BETWEEN 1 AND 16384),
 created_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS agent_thoughts_conversation ON agent_thoughts(conversation_id, turn_id)`,
		`CREATE INDEX IF NOT EXISTS agent_thoughts_age ON agent_thoughts(created_at)`,
		`CREATE TABLE IF NOT EXISTS thought_prefs (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 show_thoughts INTEGER NOT NULL DEFAULT 0 CHECK(show_thoughts IN (0, 1))
)`,
		`INSERT OR IGNORE INTO thought_prefs(id, show_thoughts) VALUES (1, 0)`,
		"PRAGMA user_version = 39",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 39: %w", err)
		}
	}
	return nil
}
