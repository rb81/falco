// These tests cover scoped, bounded search of durable conversation turns.
package inbox_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestSearchConversation checks all turn kinds, isolation, paging and index changes.
func TestSearchConversation(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	second, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := inbox.Send(ctx, db, inbox.Conversation(first), "pendingonly")
	if err != nil {
		t.Fatal(err)
	}
	unimported, err := inbox.Send(ctx, db, inbox.Conversation(first), "unimportedonly")
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Acknowledge(ctx, db, inbox.Conversation(first), pending); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"user", "assistant", "call", "tool", "review"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
			VALUES (?, ?, ?, '2026-01-01T00:00:00Z')`, first, kind, "needle "+kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
		VALUES (?, 'user', 'needle secret', '2026-01-01T00:00:00Z')`, second); err != nil {
		t.Fatal(err)
	}
	var hits []inbox.SearchHit
	var cursor int64
	for {
		page, err := inbox.Search(ctx, db, first, "needle", cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		hits = append(hits, page...)
		cursor = page[len(page)-1].ID
	}
	if len(hits) != 3 {
		t.Fatalf("scoped pages (calls and tool results are not searched): %#v", hits)
	}
	for i, kind := range []string{"user", "assistant", "review"} {
		if hits[i].Kind != kind || hits[i].Excerpt != "needle "+kind {
			t.Fatalf("turn %d: %#v", i, hits[i])
		}
	}
	for _, query := range []string{"pendingonly", "unimportedonly", "secret", `needle OR secret`, `needle" OR "secret`, `needle' OR 1=1 --`, "*"} {
		got, err := inbox.Search(ctx, db, first, query, 0, 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("query %q: %#v, %v", query, got, err)
		}
	}
	if got, err := inbox.Search(ctx, db, first, "needle user", 0, 10); err != nil || len(got) != 1 || got[0].Kind != "user" {
		t.Fatalf("combined terms: %#v, %v", got, err)
	}
	if _, err := inbox.Search(ctx, db, first+"' OR 1=1 --", "needle", 0, 10); !errors.Is(err, inbox.ErrNotFound) {
		t.Fatalf("injected conversation ID: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, inbox_id, created_at)
		VALUES (?, 'user', 'unimportedonly', ?, 'date')`, first, unimported); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, err := inbox.Search(ctx, db, first, "unimportedonly", 0, 10); err != nil || len(got) != 0 {
		t.Fatalf("rolled-back turn: %#v, %v", got, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, inbox_id, created_at)
		VALUES (?, 'user', 'unimportedonly', ?, 'date')`, first, unimported); err != nil {
		t.Fatal(err)
	}
	if got, err := inbox.Search(ctx, db, first, "unimportedonly", 0, 10); err != nil || len(got) != 1 {
		t.Fatalf("imported turn: %#v, %v", got, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversation_turns SET content = 'replacement' WHERE id = ?`, hits[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM conversation_turns WHERE id = ?`, hits[1].ID); err != nil {
		t.Fatal(err)
	}
	got, err := inbox.Search(ctx, db, first, "needle", 0, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("updated index: %#v, %v", got, err)
	}
	got, err = inbox.Search(ctx, db, first, "replacement", 0, 10)
	if err != nil || len(got) != 1 || got[0].ID != hits[0].ID {
		t.Fatalf("replacement index: %#v, %v", got, err)
	}
}

// TestSearchBoundsAndFailures rejects invalid inputs and propagates database errors.
func TestSearchBoundsAndFailures(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	content := "needle " + strings.Repeat("界", 700)
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
		VALUES (?, 'assistant', ?, 'date')`, id, content); err != nil {
		t.Fatal(err)
	}
	hits, err := inbox.Search(ctx, db, id, "needle", 0, 1)
	if err != nil || len(hits) != 1 || !hits[0].Truncated ||
		len(hits[0].Excerpt) > inbox.SearchMaxExcerptBytes || !utf8.ValidString(hits[0].Excerpt) {
		t.Fatalf("bounded UTF-8 excerpt: %#v, %v", hits, err)
	}
	for _, query := range []string{"", " \t", string([]byte{0xff}), "needle\x00secret",
		strings.Repeat("x", inbox.SearchMaxQueryBytes+1), strings.Repeat("x ", inbox.SearchMaxTerms+1)} {
		if _, err := inbox.Search(ctx, db, id, query, 0, 1); err == nil {
			t.Fatalf("accepted query %q", query)
		}
	}
	for _, test := range []struct {
		id    string
		after int64
		limit int
	}{{"", 0, 1}, {id, -1, 1}, {id, 0, 0}, {id, 0, inbox.SearchMaxPage + 1}} {
		if _, err := inbox.Search(ctx, db, test.id, "needle", test.after, test.limit); err == nil {
			t.Fatalf("accepted invalid page: %#v", test)
		}
	}
	if _, err := inbox.Search(ctx, db, "missing", "needle", 0, 1); !errors.Is(err, inbox.ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := inbox.Search(cancelled, db, id, "needle", 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE conversation_turns_fts`); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Search(ctx, db, id, "needle", 0, 1); err == nil {
		t.Fatal("missing index accepted")
	}
}

// TestSearchEmbeddedNUL keeps short content and bounded excerpts valid across NUL and UTF-8.
func TestSearchEmbeddedNUL(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "nul.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "needle\x00after " + strings.Repeat("x", inbox.SearchMaxExcerptBytes-len("needle\x00after ")-2)
	long := prefix + "界tail"
	exact := "needle\x00" + strings.Repeat("z", inbox.SearchMaxExcerptBytes-len("needle\x00"))
	short := "needle\x00after 界"
	for _, content := range []string{long, exact, short} {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
			VALUES (?, 'user', ?, 'date')`, id, content); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := inbox.Search(ctx, db, id, "needle", 0, 10)
	if err != nil || len(hits) != 3 {
		t.Fatalf("embedded NUL search: %#v, %v", hits, err)
	}
	if hits[0].Excerpt != "needle" || !hits[0].Truncated || !utf8.ValidString(hits[0].Excerpt) {
		t.Fatalf("UTF-8 boundary excerpt: %#v", hits[0])
	}
	if hits[1].Excerpt != exact || hits[1].Truncated {
		t.Fatalf("exact-size excerpt: %#v", hits[1])
	}
	if hits[2].Excerpt != short || hits[2].Truncated {
		t.Fatalf("short excerpt: %#v", hits[2])
	}
	hits, err = inbox.Search(ctx, db, id, "after", 0, 10)
	if err != nil || len(hits) != 2 || !strings.Contains(hits[0].Excerpt, "after") || hits[1].Excerpt != short {
		t.Fatalf("search after embedded NUL: %#v, %v", hits, err)
	}
}
