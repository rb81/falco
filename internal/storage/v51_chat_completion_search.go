// This migration adds worker-completion messages to the chat search indexes.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV51 backfills existing worker completions and tracks them going forward.
func migrateV51(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 51 {
		return nil
	}
	stmts := []string{
		`INSERT INTO conversation_turns_fts(rowid,content)
 SELECT id,content FROM conversation_turns WHERE kind='user' AND name='worker_completion'`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_insert`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_update`,
		`DROP TRIGGER IF EXISTS conversation_turns_search_delete`,
		`CREATE TRIGGER conversation_turns_search_insert AFTER INSERT ON conversation_turns
 WHEN new.kind IN ('user','assistant','review')
 AND (coalesce(new.name,'')='' OR (new.kind='user' AND new.name='worker_completion'))
 AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY') BEGIN
 INSERT INTO conversation_turns_fts(rowid,content) VALUES(new.id,new.content); END`,
		`CREATE TRIGGER conversation_turns_search_delete AFTER DELETE ON conversation_turns
 WHEN old.kind IN ('user','assistant','review')
 AND (coalesce(old.name,'')='' OR (old.kind='user' AND old.name='worker_completion'))
 AND (old.kind<>'assistant' OR trim(old.content)<>'NO_REPLY') BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content) VALUES('delete',old.id,old.content); END`,
		`CREATE TRIGGER conversation_turns_search_update AFTER UPDATE OF content,kind,name ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content)
 SELECT 'delete',old.id,old.content WHERE old.kind IN ('user','assistant','review')
  AND (coalesce(old.name,'')='' OR (old.kind='user' AND old.name='worker_completion'))
  AND (old.kind<>'assistant' OR trim(old.content)<>'NO_REPLY');
 INSERT INTO conversation_turns_fts(rowid,content)
 SELECT new.id,new.content WHERE new.kind IN ('user','assistant','review')
  AND (coalesce(new.name,'')='' OR (new.kind='user' AND new.name='worker_completion'))
  AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY'); END`,
		`DROP TRIGGER IF EXISTS chat_index_insert`,
		`DROP TRIGGER IF EXISTS chat_index_update`,
		`CREATE TRIGGER chat_index_insert AFTER INSERT ON conversation_turns
 WHEN new.kind IN ('user','assistant','review')
 AND (coalesce(new.name,'')='' OR (new.kind='user' AND new.name='worker_completion'))
 AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY') BEGIN
 INSERT OR REPLACE INTO chat_index_queue(turn_id) VALUES(new.id); END`,
		`CREATE TRIGGER chat_index_update AFTER UPDATE OF content,kind,name,conversation_id ON conversation_turns BEGIN
 DELETE FROM content_items WHERE kind='chat' AND ref=CAST(old.id AS TEXT);
 DELETE FROM chat_index_queue WHERE turn_id=old.id;
 INSERT OR REPLACE INTO chat_index_queue(turn_id) SELECT new.id
  WHERE new.kind IN ('user','assistant','review')
  AND (coalesce(new.name,'')='' OR (new.kind='user' AND new.name='worker_completion'))
  AND (new.kind<>'assistant' OR trim(new.content)<>'NO_REPLY'); END`,
		`INSERT OR IGNORE INTO chat_index_queue(turn_id)
 SELECT t.id FROM conversation_turns t
 WHERE t.kind='user' AND t.name='worker_completion'
 AND NOT EXISTS (SELECT 1 FROM content_items i WHERE i.kind='chat' AND i.ref=CAST(t.id AS TEXT))`,
		`PRAGMA user_version = 51`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 51: %w", err)
		}
	}
	return nil
}
