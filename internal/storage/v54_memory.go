// This file adds the version 54 schema step: the memory bank. A memory is a
// short note the agent was told to keep or chose to keep, with the event it
// came from, when to recall it and when it ends. Edits keep older wordings in
// memory_versions. One settings row holds the on/off switch and the number of
// suggestions per message. The searchable text of an active memory lives in the
// content store (kind "memory"); see docs/memory.md.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV54 creates the memories, memory_versions and memory_settings tables.
// It is safe to repeat.
func migrateV54(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 54 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS memories (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 title TEXT NOT NULL CHECK(length(CAST(title AS BLOB)) BETWEEN 1 AND 120),
 event TEXT NOT NULL DEFAULT '' CHECK(length(CAST(event AS BLOB)) <= 500),
 description TEXT NOT NULL CHECK(length(CAST(description AS BLOB)) BETWEEN 1 AND 2000),
 recall_when TEXT NOT NULL DEFAULT '' CHECK(length(CAST(recall_when AS BLOB)) <= 500),
 expires_at TEXT,
 weight INTEGER NOT NULL DEFAULT 0 CHECK(weight BETWEEN -2 AND 2),
 origin TEXT NOT NULL CHECK(origin IN ('owner', 'agent')),
 external INTEGER NOT NULL DEFAULT 0 CHECK(external IN (0, 1)),
 status TEXT NOT NULL CHECK(status IN ('active', 'pending', 'archived')),
 source TEXT NOT NULL DEFAULT '' CHECK(length(CAST(source AS BLOB)) <= 256),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 archived_at TEXT
)`,
		`CREATE INDEX IF NOT EXISTS memories_status ON memories(status, expires_at)`,
		`CREATE TABLE IF NOT EXISTS memory_versions (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 memory_id INTEGER NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 title TEXT NOT NULL,
 event TEXT NOT NULL,
 description TEXT NOT NULL,
 recall_when TEXT NOT NULL,
 changed_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS memory_versions_memory ON memory_versions(memory_id, id)`,
		`CREATE TABLE IF NOT EXISTS memory_settings (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0, 1)),
 suggestions INTEGER NOT NULL DEFAULT 3 CHECK(suggestions BETWEEN 1 AND 5)
)`,
		`INSERT OR IGNORE INTO memory_settings(id, enabled, suggestions) VALUES (1, 1, 3)`,
		"PRAGMA user_version = 54",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 54: %w", err)
		}
	}
	return nil
}
