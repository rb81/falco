// These tests cover semantic chat hits alongside the durable keyword index.
package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/inbox"
)

// semanticChatSearcher supplies a meaning hit only within its actual thread.
type semanticChatSearcher struct {
	id, thread string
	chunk      int64
}

// pieceChatSearcher supplies a ranked chunk with its winning vector piece.
type pieceChatSearcher struct {
	rankedChatSearch
	piece int
}

// MeaningChunkPieces returns the winning piece for the ranked chat chunk.
func (s pieceChatSearcher) MeaningChunkPieces(context.Context, string, content.Scope, []string) ([]int64, map[int64]int, string, error) {
	return s.chunks, map[int64]int{s.chunks[0]: s.piece}, "", nil
}

// TestChatMeaningUsesScoredPiece checks late vector matches are not replaced
// by the beginning of a long chunk.
func TestChatMeaningUsesScoredPiece(t *testing.T) {
	f := newSearchFixture(t)
	text := strings.Repeat("background ", 500) + "distinct ending"
	tx, err := f.loop.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	turn, item := insertRankedTurn(t, tx, f.conv, text)
	chunk := insertRankedChunk(t, tx, item, 1, text)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	piece := 0
	for {
		passage, _, err := embed.MatchedPiece(text, piece)
		if err != nil {
			t.Fatal("ending was not split into an embedded piece")
		}
		if strings.Contains(passage, "distinct ending") {
			break
		}
		piece++
	}
	f.loop.gateway.search = pieceChatSearcher{rankedChatSearch: rankedChatSearch{chunks: []int64{chunk}}, piece: piece}
	out := f.search(t, `{"query":"different wording","areas":["all_chats"],"mode":"meaning","limit":10}`)
	if len(out.Hits) != 1 || out.Hits[0].ID != fmt.Sprint(turn) || !out.Hits[0].ExcerptTruncated {
		t.Fatalf("meaning result: %+v", out)
	}
	passage, _, err := embed.MatchedPiece(text, piece)
	if err != nil || !strings.HasPrefix(passage, out.Hits[0].Excerpt) {
		t.Fatalf("excerpt did not come from scored piece: %+v %v", out, err)
	}
}

// MeaningChunkIDs returns the matching chunk only in its thread.
func (s semanticChatSearcher) MeaningChunkIDs(_ context.Context, _ string, scope content.Scope, _ []string) ([]int64, string, error) {
	if scope.Thread == "" || scope.Thread == s.thread {
		return []int64{s.chunk}, "", nil
	}
	return []int64{}, "", nil
}

// SearchMode simulates a meaning result with no words shared with the query.
func (s semanticChatSearcher) SearchMode(_ context.Context, _ string, scope content.Scope, kinds []string, offset, _ int, _ string) (embed.Page, error) {
	page := embed.Page{Mode: embed.ModeMeaning}
	if offset == 0 && len(kinds) == 1 && kinds[0] == "chat" && (scope.Thread == "" || scope.Thread == s.thread) {
		page.Hits = []embed.Hit{{Item: content.Item{Ref: s.id, Thread: s.thread}, Text: "invoice due tomorrow"}}
	}
	return page, nil
}

// TestChatHybridSearch retains keyword-only turns during backfill and finds
// related text in other chats only when the requested scope allows it.
func TestChatHybridSearch(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	other, err := inbox.CreateConversation(ctx, f.loop.db)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.loop.db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'assistant','invoice due tomorrow','d')`, other)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := content.New(f.loop.db).Save(ctx, content.Item{Kind: "chat", Ref: fmt.Sprint(id), Thread: other}, "invoice due tomorrow"); err != nil {
		t.Fatal(err)
	}
	var chunk int64
	if err := f.loop.db.QueryRow(`SELECT c.id FROM content_chunks c JOIN content_items i ON i.id=c.item_id WHERE i.kind='chat' AND i.ref=?`, fmt.Sprint(id)).Scan(&chunk); err != nil {
		t.Fatal(err)
	}
	f.loop.gateway.search = semanticChatSearcher{id: fmt.Sprint(id), thread: other, chunk: chunk}
	all := f.search(t, `{"query":"needle","areas":["all_chats"],"limit":10}`)
	if len(all.Hits) != 2 || all.Searched[0].Mode != "hybrid" {
		t.Fatalf("hybrid hits: %+v", all)
	}
	seen := map[string]bool{}
	for _, h := range all.Hits {
		seen[h.ChatID] = true
	}
	if !seen[f.conv] || !seen[other] {
		t.Fatalf("keyword or semantic hit missing: %+v", all.Hits)
	}
	current := f.search(t, `{"query":"needle","areas":["this_chat"],"limit":10}`)
	if len(current.Hits) != 1 || current.Hits[0].ChatID != f.conv {
		t.Fatalf("thread filter: %+v", current.Hits)
	}
}
