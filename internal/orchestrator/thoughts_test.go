// Tests for the chat agent's stored thoughts: saving on calls and answers,
// skipping empty text, age purge, cleanup on delete and rewind, and the
// guarantee that thoughts never reach the model or the search index.
package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
)

// thoughtRows returns every stored thought text, oldest first.
func thoughtRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT text FROM agent_thoughts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// TestThoughtsStoredOnCallAndAnswerAndNeverReplayed runs a call then an answer
// with reasoning and checks both are stored against their turns, while later
// model requests, search_conversation results and the search index never
// contain them.
func TestThoughtsStoredOnCallAndAnswerAndNeverReplayed(t *testing.T) {
	ctx := context.Background()
	var seen []string
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		raw, _ := json.Marshal(req.Messages)
		seen = append(seen, string(raw))
		calls++
		switch calls {
		case 1:
			return ConversationTurn{Reasoning: "quokkamusing one", Call: &ConversationCall{Name: "search_conversation", Arguments: []byte(`{"query":"hello","limit":3}`)}}, nil
		default:
			return ConversationTurn{Reasoning: "quokkamusing two", Answer: "Done."}, nil
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if got := thoughtRows(t, db); len(got) != 2 || got[0] != "quokkamusing one" || got[1] != "quokkamusing two" {
		t.Fatalf("stored thoughts: %q", got)
	}
	history, err := loop.History(ctx, id, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	kinds := map[int64]string{}
	for _, m := range history {
		if m.Kind == "call" || m.Kind == "assistant" {
			ids = append(ids, m.ID)
			kinds[m.ID] = m.Kind
		}
	}
	found, err := ThoughtsFor(ctx, db, id, ids)
	if err != nil || len(found) != 2 {
		t.Fatalf("thoughts for turns: %v, %v", found, err)
	}
	for turn, text := range found {
		if kinds[turn] == "call" && text != "quokkamusing one" || kinds[turn] == "assistant" && text != "quokkamusing two" {
			t.Fatalf("turn %d (%s) has %q", turn, kinds[turn], text)
		}
	}
	for i, s := range seen {
		if strings.Contains(s, "quokkamusing one") || strings.Contains(s, "quokkamusing two") {
			t.Fatalf("request %d replayed a thought: %s", i, s)
		}
	}
	var hits int
	if err := db.QueryRow(`SELECT count(*) FROM conversation_turns_fts WHERE conversation_turns_fts MATCH 'quokkamusing'`).Scan(&hits); err != nil || hits != 0 {
		t.Fatalf("thoughts in the search index: %d, %v", hits, err)
	}
}

// TestEmptyThoughtNotStored checks blank text and invalid UTF-8 are dropped
// and long text is cut at the cap.
func TestEmptyThoughtNotStored(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	for _, text := range []string{"", "  \n", "bad\xff"} {
		if err := loop.saveThought(ctx, id, 1, text); err != nil {
			t.Fatal(err)
		}
	}
	if got := thoughtRows(t, db); len(got) != 0 {
		t.Fatalf("stored %q", got)
	}
	if got := CleanThought(strings.Repeat("é", MaxThoughtBytes)); len(got) > MaxThoughtBytes || got == "" {
		t.Fatalf("cap: %d bytes", len(got))
	}
}

// TestThoughtsPurgedByAgeWhenWriting checks an old thought is removed the next
// time one is saved, while a recent one stays.
func TestThoughtsPurgedByAgeWhenWriting(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	old := time.Now().UTC().Add(-ThoughtRetention - time.Hour).Format(time.RFC3339Nano)
	recent := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	for _, c := range [][2]string{{"old", old}, {"recent", recent}} {
		if _, err := db.Exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES (?, 1, ?, ?)`, id, c[0], c[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := loop.saveThought(ctx, id, 2, "new"); err != nil {
		t.Fatal(err)
	}
	if got := thoughtRows(t, db); len(got) != 2 || got[0] != "recent" || got[1] != "new" {
		t.Fatalf("after purge: %q", got)
	}
}

// TestThoughtsRemovedOnRewindAndDelete checks thoughts follow their turns out.
func TestThoughtsRemovedOnRewindAndDelete(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Reasoning: "musing", Answer: "ok"}, nil
	}), loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(thoughtRows(t, db)) != 1 {
		t.Fatalf("setup: %v, %v", history, err)
	}
	if _, err := loop.Rewind(ctx, id, history[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := thoughtRows(t, db); len(got) != 0 {
		t.Fatalf("after rewind: %q", got)
	}
	if err := loop.saveThought(ctx, id, 99, "again"); err != nil {
		t.Fatal(err)
	}
	if err := loop.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := thoughtRows(t, db); len(got) != 0 {
		t.Fatalf("after delete: %q", got)
	}
}

// TestShowThoughtsSettingAndDeleteAll checks the setting defaults off, can be
// switched, and that DeleteAllThoughts empties the store.
func TestShowThoughtsSettingAndDeleteAll(t *testing.T) {
	ctx := context.Background()
	_, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	if on, err := ShowThoughts(ctx, db); err != nil || on {
		t.Fatalf("default: %v, %v", on, err)
	}
	if err := SetShowThoughts(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := ShowThoughts(ctx, db); !on {
		t.Fatal("not saved")
	}
	if _, err := db.Exec(`INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at) VALUES (?, 1, 'x', 'now')`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := DeleteAllThoughts(ctx, db); err != nil || n != 1 {
		t.Fatalf("delete all: %d, %v", n, err)
	}
}
