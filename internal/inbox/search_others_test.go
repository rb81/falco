// These tests cover searching the user's other chats from inside one chat.
package inbox_test

import (
	"context"
	"path/filepath"
	"testing"

	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestSearchOthers checks cross-workspace search, skipped kinds, titles and the
// fall back from all words to any word.
func TestSearchOthers(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "others.db"))
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES ('w1', 'W', 'w', 'd', 'd')`); err != nil {
		t.Fatal(err)
	}

	var ids [4]string
	for i := range ids {
		if ids[i], err = inbox.CreateConversation(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	current, other, inWorkspace, noWorkspace := ids[0], ids[1], ids[2], ids[3]
	if _, err := db.ExecContext(ctx, `UPDATE conversations SET workspace_id = 'w1' WHERE id = ?`, inWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversations SET title = 'Toys' WHERE id = ?`, other); err != nil {
		t.Fatal(err)
	}
	add := func(conversation, kind, text string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
			VALUES (?, ?, ?, 'd')`, conversation, kind, text); err != nil {
			t.Fatal(err)
		}
	}
	add(current, "user", "lego here")
	add(other, "user", "lego bricks are fun")
	add(other, "call", "lego call")
	add(inWorkspace, "user", "lego in another workspace")
	add(noWorkspace, "assistant", "lego and trains")
	hits, err := inbox.SearchOthers(ctx, db, current, "lego", 0, 10)
	if err != nil || len(hits) != 3 || hits[0].ConversationID != other || hits[0].Title != "Toys" ||
		hits[1].ConversationID != inWorkspace || hits[2].ConversationID != noWorkspace {
		t.Fatalf("other chats: %#v, %v", hits, err)
	}
	hits, err = inbox.SearchOthers(ctx, db, current, "lego robots trains", 0, 10)
	if err != nil || len(hits) != 3 {
		t.Fatalf("any-word fallback: %#v, %v", hits, err)
	}
	if hits, err = inbox.SearchOthers(ctx, db, inWorkspace, "lego", 0, 10); err != nil || len(hits) != 3 {
		t.Fatalf("workspace chat sees other chats: %#v, %v", hits, err)
	}
	if _, err := inbox.SearchOthers(ctx, db, "missing", "lego", 0, 10); err == nil {
		t.Fatal("unknown chat accepted")
	}
	if _, err := inbox.ReadAround(ctx, db, "missing", other, hits[1].ID, 0, 0); err == nil {
		t.Fatal("read accepted an unknown current chat")
	}
}

// TestSearchChatsFallbackPages keeps the fallback rule consistent across pages.
func TestSearchChatsFallbackPages(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"apple one", "banana two", "apple three"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at) VALUES (?, 'user', ?, 'd')`, id, text); err != nil {
			t.Fatal(err)
		}
	}
	first, err := inbox.SearchChats(ctx, db, id, false, "apple banana", 0, 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first fallback page: %v, %v", first, err)
	}
	second, err := inbox.SearchChats(ctx, db, id, false, "apple banana", 2, 2)
	if err != nil || len(second) != 1 || second[0].ID == first[0].ID || second[0].ID == first[1].ID {
		t.Fatalf("second fallback page: %v, %v", second, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at) VALUES (?, 'user', 'apple banana', 'd')`, id); err != nil {
		t.Fatal(err)
	}
	second, err = inbox.SearchChats(ctx, db, id, false, "apple banana", 1, 2)
	if err != nil || len(second) != 0 {
		t.Fatalf("all-word results must not fall back on later pages: %v, %v", second, err)
	}
}
