// These tests cover upgrading and rolling back the conversation search index.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"falco/internal/inbox"
)

// TestConversationSearchUpgrade indexes existing turns without changing inbox history.
func TestConversationSearchUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + inboxSchema + conversationSchema + legacyAuxiliarySchema + `
		INSERT INTO conversations VALUES('first', 'date'), ('second', 'date');
		INSERT INTO inbox_messages(id, conversation_id, content, created_at, delivered)
			VALUES (10, 'first', 'original keyword', '2026-01-01T00:00:00Z', 1),
			(11, 'first', 'pending keyword', '2026-01-01T00:00:01Z', 0);
		INSERT INTO conversation_turns(id, conversation_id, kind, content, inbox_id, created_at)
			VALUES (20, 'first', 'user', 'original keyword', 10, 'date'),
			(21, 'first', 'assistant', 'reply keyword', NULL, 'date'),
			(22, 'second', 'tool', 'other keyword', NULL, 'date');
		PRAGMA user_version=5;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := inbox.Search(ctx, db, "first", "keyword", 0, 10)
		if err != nil || len(hits) != 2 || hits[0].ID != 20 || hits[1].ID != 21 {
			t.Fatalf("migrated search: %#v, %v", hits, err)
		}
		messages, err := inbox.History(ctx, db, inbox.Conversation("first"), 0, 10)
		if err != nil || len(messages) != 2 || messages[0].ID != 10 ||
			!messages[0].Delivered || messages[1].ID != 11 || messages[1].Delivered {
			t.Fatalf("migrated inbox: %#v, %v", messages, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestConversationSearchUpgradeRollback preserves the old schema when indexing fails.
func TestConversationSearchUpgradeRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(resultsSchema + workersSchema + inboxSchema + conversationSchema + legacyAuxiliarySchema + `
		INSERT INTO conversations VALUES('first', 'date');
		INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
			VALUES('first', 'review', 'preserved', 'date');
		CREATE TRIGGER conversation_turns_search_insert AFTER INSERT ON conversations BEGIN SELECT 1; END;
		PRAGMA user_version=5;`); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(ctx, path); err == nil {
		db.Close()
		t.Fatal("index name collision accepted")
	}
	var version, indexCount int
	var content string
	if err := old.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("version after rollback: %d, %v", version, err)
	}
	if err := old.QueryRow(`SELECT content FROM conversation_turns`).Scan(&content); err != nil || content != "preserved" {
		t.Fatalf("turn after rollback: %q, %v", content, err)
	}
	if err := old.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='conversation_turns_fts'`).Scan(&indexCount); err != nil || indexCount != 0 {
		t.Fatalf("index after rollback: %d, %v", indexCount, err)
	}
}
