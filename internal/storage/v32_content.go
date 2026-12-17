// This file adds the version 32 schema: the content tables behind Falco's
// search. Every piece of searchable text is stored as an item (one piece of
// text from one source, such as a message or a worker result) split into small
// chunks. Keyword search runs over the chunks with SQLite FTS5. The embed_state
// column is the queue for the optional embedding layer: a chunk is searchable
// by keyword as soon as it is saved, and by meaning only after it is embedded.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV32 adds the content tables, their index and the FTS triggers. Existing
// data is not touched, and the step can be repeated safely.
func migrateV32(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 32 {
		return nil
	}
	for _, stmt := range []string{
		// kind names the source ("result", "message"); ref identifies the text
		// within that source. workspace is empty for global content. Saving
		// the same (kind, ref) again replaces the old text.
		`CREATE TABLE IF NOT EXISTS content_items (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 kind TEXT NOT NULL CHECK(length(kind) BETWEEN 1 AND 64),
 ref TEXT NOT NULL CHECK(length(CAST(ref AS BLOB)) BETWEEN 1 AND 1024),
 workspace TEXT NOT NULL DEFAULT '' CHECK(length(CAST(workspace AS BLOB)) <= 128),
 thread TEXT NOT NULL DEFAULT '' CHECK(length(CAST(thread AS BLOB)) <= 128),
 title TEXT NOT NULL DEFAULT '' CHECK(length(CAST(title AS BLOB)) <= 512),
 bytes INTEGER NOT NULL CHECK(bytes >= 0),
 chunk_count INTEGER NOT NULL CHECK(chunk_count >= 0),
 truncated INTEGER NOT NULL CHECK(truncated IN (0, 1)),
 created_at TEXT NOT NULL,
 UNIQUE(kind, ref)
)`,
		`CREATE INDEX IF NOT EXISTS content_items_scope ON content_items(workspace, kind)`,
		// Chunks are never edited; the whole item is replaced instead. Ids are
		// never reused (AUTOINCREMENT), so an id held by a caller or a vector can
		// never point at different content later.
		`CREATE TABLE IF NOT EXISTS content_chunks (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 item_id INTEGER NOT NULL REFERENCES content_items(id) ON DELETE CASCADE,
 number INTEGER NOT NULL CHECK(number >= 1),
 text TEXT NOT NULL,
 hash TEXT NOT NULL CHECK(length(hash) = 64),
 embed_state TEXT NOT NULL DEFAULT 'pending' CHECK(embed_state IN ('pending', 'done', 'skipped', 'failed')),
 embed_reason TEXT NOT NULL DEFAULT '',
 UNIQUE(item_id, number)
)`,
		`CREATE INDEX IF NOT EXISTS content_chunks_embed ON content_chunks(embed_state, id)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS content_chunks_fts USING fts5(text, content='content_chunks', content_rowid='id')`,
		`CREATE TRIGGER IF NOT EXISTS content_chunks_insert AFTER INSERT ON content_chunks BEGIN
 INSERT INTO content_chunks_fts(rowid, text) VALUES (new.id, new.text);
END`,
		`CREATE TRIGGER IF NOT EXISTS content_chunks_delete AFTER DELETE ON content_chunks BEGIN
 INSERT INTO content_chunks_fts(content_chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
END`,
		"PRAGMA user_version = 32",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 32: %w", err)
		}
	}
	return nil
}
