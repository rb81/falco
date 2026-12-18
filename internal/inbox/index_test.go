// These tests cover durable chat backfill and source lifecycle changes.
package inbox_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"falco/internal/content"
	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestChatIndexRestartAndLifecycle exercises restart, changes and removal.
func TestChatIndexRestartAndLifecycle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "chat.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var first int64
	for i := 0; i < 80; i++ {
		result, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user',?,'d')`, chat, fmt.Sprintf("message %d", i))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := result.LastInsertId()
		if i == 0 {
			first = id
		}
	}
	// Simulate a database upgraded with existing turns.
	if _, err := db.ExecContext(ctx, `DELETE FROM chat_index_queue; UPDATE chat_index_progress SET cursor=0,boundary=(SELECT max(id) FROM conversation_turns)`); err != nil {
		t.Fatal(err)
	}
	if busy, err := inbox.IndexChatsBatch(ctx, db); err != nil || !busy {
		t.Fatalf("first batch: %v %v", busy, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind='chat'`).Scan(&count); err != nil || count != 8 {
		t.Fatalf("bounded batch: %d %v", count, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for range 20 {
		busy, err := inbox.IndexChatsBatch(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if !busy {
			break
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind='chat'`).Scan(&count); err != nil || count != 80 {
		t.Fatalf("resumed index: %d %v", count, err)
	}
	ref := strconv.FormatInt(first, 10)
	if _, err := db.ExecContext(ctx, `UPDATE conversation_turns SET content='edited' WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := content.New(db).Find(ctx, "chat", ref); err != content.ErrNotFound {
		t.Fatalf("stale indexed text survived edit: %v", err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err != nil {
		t.Fatal(err)
	}
	hits, err := content.New(db).Search(ctx, "edited", content.Scope{Everywhere: true}, []string{"chat"}, 0, 10)
	if err != nil || len(hits) != 1 || hits[0].Item.Thread != chat {
		t.Fatalf("edited hit: %+v %v", hits, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM conversation_turns WHERE conversation_id=?`, chat); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind='chat'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted index: %d %v", count, err)
	}
}

// TestChatIndexExclusions checks that control events and invalid or empty text
// cannot silently be treated as successfully indexed.
func TestChatIndexExclusions(t *testing.T) {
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
	for _, row := range []struct{ kind, name, text string }{
		{"call", "", "control metadata"}, {"user", "event", "internal event"},
		{"user", "worker_completion", "workercompletionsearchtoken"},
		{"assistant", "", "NO_REPLY"},
		{"user", "", ""}, {"assistant", "", string([]byte{0xff})},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at) VALUES(?,?,?,?,'d')`, chat, row.kind, row.name, row.text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err != nil {
		t.Fatal(err)
	}
	var failed, skipped, pending int
	if err := db.QueryRow(`SELECT coalesce(sum(state='failed'),0),coalesce(sum(state='skipped'),0),coalesce(sum(state='pending'),0) FROM chat_index_queue`).Scan(&failed, &skipped, &pending); err != nil || failed != 1 || skipped != 1 || pending != 0 {
		t.Fatalf("queue: failed=%d skipped=%d pending=%d err=%v", failed, skipped, pending, err)
	}
	for _, q := range []string{"control", "event", "NO_REPLY"} {
		hits, err := inbox.SearchChats(ctx, db, chat, false, q, 0, 10)
		if err != nil || len(hits) != 0 {
			t.Fatalf("control search %s: %v %v", q, hits, err)
		}
	}
	hits, err := inbox.SearchChats(ctx, db, chat, false, "workercompletionsearchtoken", 0, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("worker completion search: %v %v", hits, err)
	}
	var completionID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM conversation_turns WHERE conversation_id=? AND name='worker_completion'`, chat).Scan(&completionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversation_turns SET content='replacementcompletionsearchtoken' WHERE id=?`, completionID); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{"workercompletionsearchtoken": 0, "replacementcompletionsearchtoken": 1} {
		hits, err := inbox.SearchChats(ctx, db, chat, false, query, 0, 10)
		if err != nil || len(hits) != want {
			t.Fatalf("updated completion search for %q: %v %v", query, hits, err)
		}
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM conversation_turns WHERE id=?`, completionID); err != nil {
		t.Fatal(err)
	}
	if hits, err := inbox.SearchChats(ctx, db, chat, false, "replacementcompletionsearchtoken", 0, 10); err != nil || len(hits) != 0 {
		t.Fatalf("deleted worker completion remained searchable: %v %v", hits, err)
	}
}

// TestChatIndexFailureRetainsQueue retries a failed transaction without
// exposing a partially written item.
func TestChatIndexFailureRetainsQueue(t *testing.T) {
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
	if _, err := db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user','retryable','d');
 CREATE TRIGGER reject_chat_chunk BEFORE INSERT ON content_chunks BEGIN SELECT RAISE(FAIL, 'test failure'); END`, chat); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err == nil {
		t.Fatal("index failure was not returned")
	}
	var queued, items int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM chat_index_queue WHERE state='pending'),(SELECT count(*) FROM content_items WHERE kind='chat')`).Scan(&queued, &items); err != nil || queued != 1 || items != 0 {
		t.Fatalf("failure was not rolled back: queued=%d items=%d err=%v", queued, items, err)
	}
	if _, err := db.Exec(`DROP TRIGGER reject_chat_chunk`); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind='chat'`).Scan(&items); err != nil || items != 1 {
		t.Fatalf("retry failed: %d %v", items, err)
	}
}
