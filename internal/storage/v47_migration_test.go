// These tests cover the chat search upgrade and its metadata exclusion.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV47RemovesControlText checks old FTS entries and future trigger changes.
func TestV47RemovesControlText(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TRIGGER conversation_turns_search_insert;
 DROP TRIGGER conversation_turns_search_update;
 DROP TRIGGER conversation_turns_search_delete;
 DROP TRIGGER chat_index_insert;
 DROP TRIGGER chat_index_update;
 DROP TRIGGER chat_index_delete;
 DROP TABLE chat_index_queue;
 DROP TABLE chat_index_progress;
 CREATE TRIGGER conversation_turns_search_insert AFTER INSERT ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(rowid,content) VALUES(new.id,new.content); END;
 CREATE TRIGGER conversation_turns_search_delete AFTER DELETE ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content) VALUES('delete',old.id,old.content); END;
 CREATE TRIGGER conversation_turns_search_update AFTER UPDATE ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts,rowid,content) VALUES('delete',old.id,old.content);
 INSERT INTO conversation_turns_fts(rowid,content) VALUES(new.id,new.content); END;
 INSERT INTO conversations(id,created_at) VALUES('c','d');
 INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at) VALUES
 ('c','user','','normalword','d'),('c','call','tool','secretcontrol','d'),('c','user','event','secretevent','d'),
 ('c','assistant','','NO_REPLY','d');`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateV47(ctx, tx, 46); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]int{"normalword": 1, "secretcontrol": 0, "secretevent": 0, "NO_REPLY": 0} {
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM conversation_turns_fts WHERE conversation_turns_fts MATCH ?`, word).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: %d %v", word, count, err)
		}
	}
	if _, err := db.Exec(`UPDATE conversation_turns SET kind='call' WHERE content='normalword'`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM conversation_turns_fts WHERE conversation_turns_fts MATCH 'normalword'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("changed kind remains indexed: %d %v", count, err)
	}
}
