// These tests cover complete chat candidate ranking before the output window.
package orchestrator

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
)

// rankedChatSearch returns a fixed complete meaning ranking.
type rankedChatSearch struct{ chunks []int64 }

// SearchMode supplies an unused keyword fallback for the gateway interface.
func (rankedChatSearch) SearchMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	return embed.Page{Mode: embed.ModeKeyword}, nil
}

// MeaningChunkIDs returns all ranked chunk IDs in one pass.
func (s rankedChatSearch) MeaningChunkIDs(context.Context, string, content.Scope, []string) ([]int64, string, error) {
	return s.chunks, "", nil
}

// insertRankedTurn adds a source turn and a content item for ranking tests.
func insertRankedTurn(t *testing.T, tx *sql.Tx, chat, text string) (int64, int64) {
	t.Helper()
	res, err := tx.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at) VALUES(?,'user',?,'d')`, chat, text)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	res, err = tx.Exec(`INSERT INTO content_items(kind,ref,thread,title,bytes,chunk_count,truncated,created_at)
 VALUES('chat',?,?,'',?,1,0,'d')`, fmt.Sprint(turn), chat, len(text))
	if err != nil {
		t.Fatal(err)
	}
	item, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return turn, item
}

// insertRankedChunk adds one searchable chunk to an indexed turn.
func insertRankedChunk(t *testing.T, tx *sql.Tx, item int64, number int, text string) int64 {
	t.Helper()
	res, err := tx.Exec(`INSERT INTO content_chunks(item_id,number,text,hash) VALUES(?,?,?,?)`, item, number, text, strings.Repeat("0", 64))
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// insertRankedChat creates a separate conversation for a ranking candidate.
func insertRankedChat(t *testing.T, tx *sql.Tx, id string) {
	t.Helper()
	if _, err := tx.Exec(`INSERT INTO conversations(id,created_at) VALUES(?,'d')`, id); err != nil {
		t.Fatal(err)
	}
}

// TestChatMeaningGroupsThreads keeps the best turn per chat before paging,
// while literal keyword search still returns individual turns.
func TestChatMeaningGroupsThreads(t *testing.T) {
	f := newSearchFixture(t)
	tx, err := f.loop.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insertRankedChat(t, tx, "first")
	insertRankedChat(t, tx, "second")
	var chunks []int64
	var best int64
	for i := 0; i < 25; i++ {
		turn, item := insertRankedTurn(t, tx, "first", "groupingneedle first")
		if i == 0 {
			best = turn
		}
		chunks = append(chunks, insertRankedChunk(t, tx, item, 1, "groupingneedle first"))
	}
	last, item := insertRankedTurn(t, tx, "second", "groupingneedle second")
	chunks = append(chunks, insertRankedChunk(t, tx, item, 1, "groupingneedle second"))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.loop.gateway.search = rankedChatSearch{chunks: chunks}
	first := f.search(t, `{"query":"groupingneedle","areas":["all_chats"],"mode":"meaning","limit":1}`)
	if len(first.Hits) != 1 || first.Hits[0].ID != fmt.Sprint(best) || !first.More {
		t.Fatalf("first page: %+v", first)
	}
	second := f.search(t, `{"query":"groupingneedle","areas":["all_chats"],"mode":"meaning","offset":1,"limit":1}`)
	if len(second.Hits) != 1 || second.Hits[0].ID != fmt.Sprint(last) || second.More {
		t.Fatalf("second page: %+v", second)
	}
	keyword := f.search(t, `{"query":"groupingneedle","areas":["all_chats"],"mode":"keyword","limit":20}`)
	if len(keyword.Hits) != 20 || !keyword.More {
		t.Fatalf("keyword turns were grouped: %+v", keyword)
	}
}

// TestChatRankingPassesDuplicateHeavyChunks reaches a third turn after more
// than ten thousand higher-ranked chunks from the first two turns.
func TestChatRankingPassesDuplicateHeavyChunks(t *testing.T) {
	f := newSearchFixture(t)
	tx, err := f.loop.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var chunks []int64
	var last int64
	for group := 0; group < 3; group++ {
		chat := fmt.Sprintf("ranked-%d", group)
		insertRankedChat(t, tx, chat)
		turn, item := insertRankedTurn(t, tx, chat, fmt.Sprintf("passage group %d", group))
		last = turn
		n := 1
		if group < 2 {
			n = 5050
		}
		for i := 1; i <= n; i++ {
			chunks = append(chunks, insertRankedChunk(t, tx, item, i, "passage"))
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.loop.gateway.search = rankedChatSearch{chunks: chunks}
	out := f.search(t, `{"query":"no-keyword-match","areas":["all_chats"],"mode":"meaning","offset":2,"limit":1}`)
	if len(out.Hits) != 1 || out.Hits[0].ID != fmt.Sprint(last) || out.More {
		t.Fatalf("later turn was lost: %+v", out)
	}
}

// TestChatRankingFusesDeepOverlap promotes a turn ranked 101st in both lists.
func TestChatRankingFusesDeepOverlap(t *testing.T) {
	f := newSearchFixture(t)
	tx, err := f.loop.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var chunks []int64
	for i := range 100 {
		chat := fmt.Sprintf("semantic-%d", i)
		insertRankedChat(t, tx, chat)
		_, item := insertRankedTurn(t, tx, chat, "semantic passage")
		chunks = append(chunks, insertRankedChunk(t, tx, item, 1, "semantic passage"))
	}
	insertRankedChat(t, tx, "overlap")
	target, item := insertRankedTurn(t, tx, "overlap", "uniqueword shared")
	chunks = append(chunks, insertRankedChunk(t, tx, item, 1, "semantic passage"))
	for i := range 100 {
		chat := fmt.Sprintf("keyword-%d", i)
		insertRankedChat(t, tx, chat)
		_, item := insertRankedTurn(t, tx, chat, "uniqueword keyword")
		insertRankedChunk(t, tx, item, 1, "uniqueword keyword")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	f.loop.gateway.search = rankedChatSearch{chunks: chunks}
	found := false
	for offset := 0; offset < 100; offset += 20 {
		out := f.search(t, fmt.Sprintf(`{"query":"uniqueword","areas":["all_chats"],"mode":"hybrid","offset":%d,"limit":20}`, offset))
		for _, h := range out.Hits {
			found = found || h.ID == fmt.Sprint(target)
		}
	}
	if !found {
		t.Fatal("the overlapping turn was omitted from the top 100")
	}
}
