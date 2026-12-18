// This test checks the worker-completion search migration and historical backfill.
package storage_test

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestWorkerCompletionSearchMigration backfills keyword and content indexes.
func TestWorkerCompletionSearchMigration(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	chat, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"conversation_turns_search_insert", "conversation_turns_search_update", "conversation_turns_search_delete",
		"chat_index_insert", "chat_index_update",
	} {
		if _, err := db.ExecContext(ctx, `DROP TRIGGER `+name); err != nil {
			t.Fatal(err)
		}
	}
	text := strings.Repeat("background ", 150) + " Abu Dhabi"
	result, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at)
		VALUES(?,'user','worker_completion',?,'d')`, chat, text)
	if err != nil {
		t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA user_version=50`); err != nil {
		t.Fatal(err)
	}
	if err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != storage.CurrentSchemaVersion {
		t.Fatalf("schema version: %d %v", version, err)
	}
	hits, err := inbox.SearchChats(ctx, db, chat, false, "Abu Dhabi", 0, 10)
	if err != nil || len(hits) != 1 || hits[0].ID != id ||
		!strings.Contains(hits[0].Excerpt, "Abu Dhabi") || !hits[0].Truncated {
		t.Fatalf("migrated worker-completion keyword hit: %+v %v", hits, err)
	}
	var queued int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM chat_index_queue WHERE turn_id=? AND state='pending'`, id).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("historical worker completion was not queued: %d %v", queued, err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err != nil {
		t.Fatal(err)
	}
	items, err := content.New(db).Search(ctx, "Abu Dhabi", content.Scope{Everywhere: true}, []string{"chat"}, 0, 10)
	if err != nil || len(items) != 1 || items[0].Item.Ref != strconv.FormatInt(id, 10) {
		t.Fatalf("historical worker completion content hit: %+v %v", items, err)
	}
}
