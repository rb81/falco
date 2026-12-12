// Tests for preserving the inbox while adding conversation state.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"falco/internal/inbox"
)

// TestConversationMigrationKeepsInbox preserves pending and delivered messages.
func TestConversationMigrationKeepsInbox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + inboxSchema + `
		INSERT INTO conversations(id, created_at) VALUES ('conversation', '2026-01-01T00:00:00Z');
		INSERT INTO inbox_messages(conversation_id, content, created_at, delivered) VALUES
			('conversation', 'delivered', '2026-01-01T00:00:00Z', 1),
			('conversation', 'pending', '2026-01-01T00:00:01Z', 0);
		PRAGMA user_version = 3`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	history, err := inbox.History(context.Background(), db, inbox.Conversation("conversation"), 0, 10)
	if err != nil || len(history) != 2 || !history[0].Delivered || history[1].Delivered ||
		history[0].Content != "delivered" || history[1].Content != "pending" {
		t.Fatalf("migrated inbox: %#v, %v", history, err)
	}
}
