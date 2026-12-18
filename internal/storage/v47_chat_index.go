// This migration queues chat text for the content index without blocking startup.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV47 records a stable backfill boundary and tracks later turn changes.
func migrateV47(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 47 {
		return nil
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='chat_index_progress'`).Scan(&exists); err != nil {
		return fmt.Errorf("migrate to version 47: %w", err)
	}
	if exists != 0 {
		var objects int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE
 (type='table' AND name='chat_index_queue') OR (type='trigger' AND name IN
 ('chat_index_insert','chat_index_update','chat_index_delete','conversation_turns_search_insert','conversation_turns_search_update','conversation_turns_search_delete'))`).Scan(&objects); err != nil {
			return fmt.Errorf("migrate to version 47: %w", err)
		}
		if objects != 7 {
			return fmt.Errorf("migrate to version 47: incompatible chat index schema")
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 47`)
		return err
	}
	for _, stmt := range []string{
		// The old FTS index also held tool calls and event metadata. Remove
		// those entries before installing triggers that admit human-facing text.
		`INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content)
 SELECT 'delete',id,content FROM conversation_turns WHERE kind NOT IN ('user','assistant','review') OR coalesce(name,'')<>'' OR (kind='assistant' AND trim(content)='NO_REPLY')`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_insert`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_update`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_delete`,
		`CREATE TRIGGER conversation_turns_search_insert AFTER INSERT ON conversation_turns
 WHEN new.kind IN ('user','assistant','review') AND coalesce(new.name,'')='' AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY') BEGIN
 INSERT INTO conversation_turns_fts(rowid,content) VALUES(new.id,new.content); END`,
		`CREATE TRIGGER conversation_turns_search_delete AFTER DELETE ON conversation_turns
 WHEN old.kind IN ('user','assistant','review') AND coalesce(old.name,'')='' AND (old.kind<>'assistant' OR trim(old.content)<>'NO_REPLY') BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content) VALUES('delete',old.id,old.content); END`,
		`CREATE TRIGGER conversation_turns_search_update AFTER UPDATE OF content,kind,name ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content)
 SELECT 'delete',old.id,old.content WHERE old.kind IN ('user','assistant','review') AND coalesce(old.name,'')='' AND (old.kind<>'assistant' OR trim(old.content)<>'NO_REPLY');
 INSERT INTO conversation_turns_fts(rowid,content)
 SELECT new.id,new.content WHERE new.kind IN ('user','assistant','review') AND coalesce(new.name,'')='' AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY'); END`,
		`CREATE TABLE IF NOT EXISTS chat_index_progress (id INTEGER PRIMARY KEY CHECK(id=1), cursor INTEGER NOT NULL, boundary INTEGER NOT NULL)`,
		`INSERT OR IGNORE INTO chat_index_progress SELECT 1, 0, coalesce(max(id), 0) FROM conversation_turns`,
		`CREATE TABLE IF NOT EXISTS chat_index_queue (turn_id INTEGER PRIMARY KEY, state TEXT NOT NULL DEFAULT 'pending', reason TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS mail_index_failures (message_id INTEGER PRIMARY KEY REFERENCES channel_messages(id) ON DELETE CASCADE, reason TEXT NOT NULL)`,
		`CREATE TRIGGER IF NOT EXISTS chat_index_insert AFTER INSERT ON conversation_turns WHEN new.kind IN ('user','assistant','review') AND coalesce(new.name,'') = '' AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY') BEGIN
 INSERT OR REPLACE INTO chat_index_queue(turn_id) VALUES(new.id); END`,
		`CREATE TRIGGER IF NOT EXISTS chat_index_update AFTER UPDATE OF content, kind, name, conversation_id ON conversation_turns BEGIN
 DELETE FROM content_items WHERE kind='chat' AND ref=CAST(old.id AS TEXT);
 DELETE FROM chat_index_queue WHERE turn_id=old.id;
 INSERT OR REPLACE INTO chat_index_queue(turn_id) SELECT new.id WHERE new.kind IN ('user','assistant','review') AND coalesce(new.name,'') = '' AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY'); END`,
		`CREATE TRIGGER IF NOT EXISTS chat_index_delete AFTER DELETE ON conversation_turns BEGIN
 DELETE FROM content_items WHERE kind='chat' AND ref=CAST(old.id AS TEXT);
 DELETE FROM chat_index_queue WHERE turn_id=old.id; END`,
		`DELETE FROM content_vectors WHERE chunk_id IN (SELECT id FROM content_chunks WHERE length(CAST(text AS BLOB)) > 11878)
 AND EXISTS (SELECT 1 FROM embed_settings WHERE provider='inference')`,
		`UPDATE embed_settings SET generation=generation+1, reindexing=1 WHERE provider='inference'
 AND EXISTS (SELECT 1 FROM content_chunks WHERE length(CAST(text AS BLOB)) > 11878 AND embed_state='done')`,
		`UPDATE content_chunks SET embed_state='pending', embed_reason='' WHERE length(CAST(text AS BLOB)) > 11878 AND embed_state='done'
 AND EXISTS (SELECT 1 FROM embed_settings WHERE provider='inference')`,
		`PRAGMA user_version = 47`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 47: %w", err)
		}
	}
	return nil
}
