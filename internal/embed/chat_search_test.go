// These tests connect chat indexing to the actual embedding search service.
package embed

import (
	"context"
	"fmt"
	"testing"

	"falco/internal/content"
	"falco/internal/inbox"
)

// TestChatMeaningAndDeletion verifies semantic worker-completion search, scope and vector removal.
func TestChatMeaningAndDeletion(t *testing.T) {
	ctx := context.Background()
	s, _, engine := fixture(t)
	engine.topics = map[string]int{"invoice": 1, "pay": 1, "trail": 2}
	first, err := inbox.CreateConversation(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}

	other, err := inbox.CreateConversation(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,name,content,created_at)
		VALUES(?,'user','worker_completion','invoice tomorrow','d')`, first)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := inbox.IndexChatsBatch(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	page, err := s.SearchMode(ctx, "pay", content.Scope{Everywhere: true, Thread: first}, []string{"chat"}, 0, 10, ModeHybrid)
	if err != nil || page.Mode != ModeHybrid || len(page.Hits) != 1 || page.Hits[0].Item.Ref != fmt.Sprint(id) || page.Hits[0].Via != "meaning" {
		t.Fatalf("semantic chat hit: %+v %v", page, err)
	}
	page, err = s.SearchMode(ctx, "pay", content.Scope{Everywhere: true, Thread: other}, []string{"chat"}, 0, 10, ModeHybrid)
	if err != nil || len(page.Hits) != 0 {
		t.Fatalf("other thread: %+v %v", page, err)
	}
	if _, err := s.db.Exec(`DELETE FROM conversation_turns WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	var vectors int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&vectors); err != nil || vectors != 0 {
		t.Fatalf("deleted chat vectors: %d %v", vectors, err)
	}
}

// TestChatEditDuringEmbedding drops the old vector and indexes the replacement.
func TestChatEditDuringEmbedding(t *testing.T) {
	ctx := context.Background()
	s, _, engine := fixture(t)
	chat, err := inbox.CreateConversation(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user','old passage','d')`, chat)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := inbox.IndexChatsBatch(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	engine.onEmbed = func() {
		engine.onEmbed = nil
		if _, err := s.db.Exec(`UPDATE conversation_turns SET content='new passage' WHERE id=?`, id); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	var vectors int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&vectors); err != nil || vectors != 0 {
		t.Fatalf("stale vector: %d %v", vectors, err)
	}
	if _, err := inbox.IndexChatsBatch(ctx, s.db); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	page, err := s.SearchMode(ctx, "new", content.Scope{Everywhere: true}, []string{"chat"}, 0, 10, ModeHybrid)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Text != "new passage" {
		t.Fatalf("replacement: %+v %v", page, err)
	}
}
