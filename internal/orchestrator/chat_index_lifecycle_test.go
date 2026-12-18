// These tests exercise the real rewind, resend and deletion paths.
package orchestrator

import (
	"context"
	"strings"
	"testing"

	"falco/internal/inbox"
)

// TestWorkerCompletionSearchExcerptShowsTheMatch checks exact chat lookups can
// identify matching text late in a worker-completion turn.
func TestWorkerCompletionSearchExcerptShowsTheMatch(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	text := strings.Repeat("background ", 150) + "Abu Dhabi"
	if _, err := f.loop.db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at)
		VALUES(?,'user','worker_completion',?,'d')`, f.conv, text); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, f.loop.db); err != nil {
		t.Fatal(err)
	}
	out := f.search(t, `{"query":"Abu Dhabi","areas":["all_chats"],"mode":"keyword","limit":10}`)
	if len(out.Hits) != 1 || !strings.Contains(out.Hits[0].Excerpt, "Abu Dhabi") || !out.Hits[0].ExcerptTruncated {
		t.Fatalf("worker completion match excerpt: %+v", out.Hits)
	}
}

// TestChatIndexRewindResendDelete removes old search data and indexes a resend.
func TestChatIndexRewindResendDelete(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	res, err := f.loop.db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user','oldmessage','d')`, f.conv)
	if err != nil {
		t.Fatal(err)
	}
	turn, _ := res.LastInsertId()
	if _, err := f.loop.db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'assistant','oldanswer','d')`, f.conv); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, f.loop.db); err != nil {
		t.Fatal(err)
	}
	if _, err := f.loop.db.Exec(`INSERT INTO content_vectors(chunk_id,piece,model,dims,vec)
 SELECT c.id,0,'test',1,zeroblob(4) FROM content_chunks c JOIN content_items i ON i.id=c.item_id
 WHERE i.kind='chat' AND i.ref IN (SELECT CAST(id AS TEXT) FROM conversation_turns WHERE conversation_id=? AND id>=?)`, f.conv, turn); err != nil {
		t.Fatal(err)
	}
	text, err := f.loop.Rewind(ctx, f.conv, turn)
	if err != nil || text != "oldmessage" {
		t.Fatalf("rewind: %q %v", text, err)
	}
	var old, vectors int
	if err := f.loop.db.QueryRow(`SELECT (SELECT count(*) FROM content_items WHERE kind='chat' AND thread=? AND ref=CAST(? AS TEXT)),
 (SELECT count(*) FROM content_vectors)`, f.conv, turn).Scan(&old, &vectors); err != nil || old != 0 || vectors != 0 {
		t.Fatalf("rewind left index data: %d items %d vectors %v", old, vectors, err)
	}
	if _, err := inbox.Send(ctx, f.loop.db, inbox.Conversation(f.conv), "replacementmessage"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.loop.importInbox(ctx, f.conv); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, f.loop.db); err != nil {
		t.Fatal(err)
	}
	hits, err := inbox.SearchChats(ctx, f.loop.db, f.conv, false, "replacementmessage", 0, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("resend search: %+v %v", hits, err)
	}
	if err := f.loop.Delete(ctx, f.conv); err != nil {
		t.Fatal(err)
	}
	if err := f.loop.db.QueryRow(`SELECT count(*) FROM content_items WHERE kind='chat' AND thread=?`, f.conv).Scan(&old); err != nil || old != 0 {
		t.Fatalf("delete left indexed turns: %d %v", old, err)
	}
}
