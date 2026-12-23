// Tests for the content store: chunking, saving and replacing, reading,
// deleting, keyword search and the scope rules that keep workspaces apart.
package content

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"falco/internal/storage"
)

// newStore opens a fresh migrated in-memory database.
func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := storage.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db)
}

// TestSplitJoinsBackExactly checks the cutting rules: pieces stay within the
// size, never split a character, and join back to the original text.
func TestSplitJoinsBackExactly(t *testing.T) {
	cases := map[string]string{
		"paragraphs": strings.Repeat("A short paragraph about budgets.\n\n", 100),
		"one word":   strings.Repeat("x", 3500),
		"unicode":    strings.Repeat("héllo wörld 日本語のテキスト ", 200),
		"lines":      strings.Repeat("line of text\n", 400),
		"short":      "tiny",
	}
	for name, text := range cases {
		chunks := Split(text, 100)
		if strings.Join(chunks, "") != text {
			t.Fatalf("%s: chunks do not join back to the text", name)
		}
		for i, c := range chunks {
			if len(c) > 100 || len(c) == 0 || !utf8.ValidString(c) {
				t.Fatalf("%s: chunk %d is %d bytes or invalid", name, i, len(c))
			}
		}
	}
	if got := Split("a\n\nb", 100); len(got) != 1 {
		t.Fatalf("text under the size must stay whole: %q", got)
	}
	if len(Split("", 100)) != 0 {
		t.Fatal("empty text must give no chunks")
	}
}

// TestSplitPrefersParagraphBreaks checks that a cut lands after a blank line
// when one is in the second half of the piece.
func TestSplitPrefersParagraphBreaks(t *testing.T) {
	text := strings.Repeat("a", 60) + "\n\n" + strings.Repeat("b", 60)
	chunks := Split(text, 100)
	if len(chunks) != 2 || !strings.HasSuffix(chunks[0], "\n\n") {
		t.Fatalf("unexpected cuts: %q", chunks)
	}
}

// TestSaveReadReplaceDelete covers the item life cycle.
func TestSaveReadReplaceDelete(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	text := strings.Repeat("The quarterly report is ready. ", 100)
	it := Item{Kind: "result", Ref: "r1", Title: "Report"}
	info, err := s.Save(ctx, it, text)
	if err != nil || info.ChunkCount != len(Split(text, ChunkBytes)) || info.Bytes != len(text) || info.Truncated {
		t.Fatalf("save: %+v %v", info, err)
	}
	var joined strings.Builder
	for start := 1; start <= info.ChunkCount; start += MaxPage {
		page, err := s.Read(ctx, info.ID, start, MaxPage)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page {
			joined.WriteString(c.Text)
		}
	}
	if joined.String() != text {
		t.Fatal("reading all pages did not return the saved text")
	}
	again, err := s.Save(ctx, it, "replacement text about invoices")
	if err != nil || again.ID == info.ID || again.ChunkCount != 1 {
		t.Fatalf("replace: %+v %v", again, err)
	}
	if _, err := s.Info(ctx, info.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old item must be gone: %v", err)
	}
	if hits, _ := s.Search(ctx, "quarterly", Scope{}, nil, 0, 10); len(hits) != 0 {
		t.Fatal("replaced text must leave the search index")
	}
	if hits, _ := s.Search(ctx, "invoices", Scope{}, nil, 0, 10); len(hits) != 1 {
		t.Fatalf("new text must be searchable: %d", len(hits))
	}
	if err := s.Delete(ctx, "result", "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find(ctx, "result", "r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted item still found: %v", err)
	}
	if hits, _ := s.Search(ctx, "invoices", Scope{}, nil, 0, 10); len(hits) != 0 {
		t.Fatal("deleted text must leave the search index")
	}
	if err := s.Delete(ctx, "result", "missing"); err != nil {
		t.Fatalf("deleting a missing item must not fail: %v", err)
	}
}

// TestDeleteTx checks the transaction-aware delete: a rolled-back transaction
// keeps the item, a committed one removes it with its chunks.
func TestDeleteTx(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	db := s.db
	if _, err := s.Save(ctx, Item{Kind: "result", Ref: "tx1", Title: "T"}, "text to index and delete"); err != nil {
		t.Fatal(err)
	}
	// Rollback leaves the item, its chunks and its search entries intact.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteTx(ctx, tx, "result", "tx1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find(ctx, "result", "tx1"); err != nil {
		t.Fatalf("rolled-back DeleteTx changed the item: %v", err)
	}
	// Commit removes everything together.
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteTx(ctx, tx, "result", "tx1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find(ctx, "result", "tx1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("committed DeleteTx did not remove the item: %v", err)
	}
	if hits, _ := s.Search(ctx, "index", Scope{}, nil, 0, 10); len(hits) != 0 {
		t.Fatal("committed DeleteTx must leave the search index")
	}
}

// TestSaveRejectsBadInput checks the argument rules and the size cut.
func TestSaveRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, it := range []Item{{Kind: "", Ref: "r"}, {Kind: "Result", Ref: "r"}, {Kind: "result", Ref: ""}, {Kind: "result", Ref: "r", Title: strings.Repeat("t", 513)}} {
		if _, err := s.Save(ctx, it, "text"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v accepted: %v", it, err)
		}
	}
	if _, err := s.Save(ctx, Item{Kind: "result", Ref: "r"}, "bad \xff text"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid UTF-8 accepted: %v", err)
	}
	info, err := s.Save(ctx, Item{Kind: "result", Ref: "big"}, strings.Repeat("word ", MaxItemBytes/5+10))
	if err != nil || !info.Truncated || info.Bytes > MaxItemBytes {
		t.Fatalf("oversized text: %+v %v", info, err)
	}
	empty, err := s.Save(ctx, Item{Kind: "result", Ref: "empty"}, "")
	if err != nil || empty.ChunkCount != 0 {
		t.Fatalf("empty text: %+v %v", empty, err)
	}
}

// TestReservedKind checks the bundled "help" kind is refused on the public
// save paths (Save and SaveTx) and admitted only through SaveBundled, and
// that bundled content is keyword-searchable by kind and replaceable on
// reseed.
func TestReservedKind(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	it := Item{Kind: "help", Ref: "help/style-pdf", Title: "PDF style"}
	if _, err := s.Save(ctx, it, "bundled pdf rules"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Save accepted a reserved kind: %v", err)
	}
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveTx(ctx, tx, it, "bundled pdf rules", Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SaveTx accepted a reserved kind: %v", err)
	}
	tx.Rollback()
	info, err := s.SaveBundled(ctx, it, "bundled pdf rules about tables")
	if err != nil || info.ChunkCount == 0 {
		t.Fatalf("SaveBundled: %+v %v", info, err)
	}
	if hits, _ := s.Search(ctx, "tables", Scope{Everywhere: true}, []string{"help"}, 0, 10); len(hits) != 1 || hits[0].Item.Ref != it.Ref {
		t.Fatalf("bundled content not searchable by kind: %v", hits)
	}
	if hits, _ := s.Search(ctx, "tables", Scope{Everywhere: true}, []string{"result"}, 0, 10); len(hits) != 0 {
		t.Fatalf("kind filter not applied: %v", hits)
	}
	// Reseeding the same ref replaces the item instead of duplicating it.
	again, err := s.SaveBundled(ctx, it, "bundled pdf rules about margins")
	if err != nil || again.ID == info.ID {
		t.Fatalf("reseed: %+v %v", again, err)
	}
	if got, _ := s.Search(ctx, "tables", Scope{Everywhere: true}, []string{"help"}, 0, 10); len(got) != 0 {
		t.Fatalf("replaced bundled text still indexed: %v", got)
	}
	if _, err := s.Find(ctx, "help", it.Ref); err != nil {
		t.Fatalf("bundled item missing: %v", err)
	}
}

// chunkIDs reads an item's chunk ids in number order straight from the
// database, so a test can see whether a save rewrote the chunk rows.
func chunkIDs(t *testing.T, db *sql.DB, itemID int64) []int64 {
	t.Helper()
	rows, err := db.Query(`SELECT id FROM content_chunks WHERE item_id = ? ORDER BY number`, itemID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// embedState reads one chunk's embed_state straight from the database.
func embedState(t *testing.T, db *sql.DB, chunkID int64) string {
	t.Helper()
	var state string
	if err := db.QueryRow(`SELECT embed_state FROM content_chunks WHERE id = ?`, chunkID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// countWhere runs a scalar count query against the database.
func countWhere(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSaveBundledIdenticalSkipsWrite checks that saving a bundled item whose
// text and metadata are identical to the stored one writes nothing: the item
// keeps its id, its chunk rows keep their ids and embed states, and its
// vectors stay, so re-seeding at startup does not re-queue the embedding
// work.
func TestSaveBundledIdenticalSkipsWrite(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	it := Item{Kind: "help", Ref: "help/style-pdf", Title: "PDF style"}
	text := strings.Repeat("PDF rules about tables and margins.\n\n", 40) // several chunks
	first, err := s.SaveBundled(ctx, it, text)
	if err != nil {
		t.Fatal(err)
	}
	before := chunkIDs(t, s.db, first.ID)
	if len(before) < 2 {
		t.Fatalf("test text should make several chunks, got %d", len(before))
	}
	// The embedding layer finished the first chunk and stored its vector.
	if _, err := s.db.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'done' WHERE id = ?`, before[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO content_vectors(chunk_id, piece, model, dims, vec) VALUES (?, 0, 'test-model', 1, x'00000000')`, before[0]); err != nil {
		t.Fatal(err)
	}
	second, err := s.SaveBundled(ctx, it, text)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatalf("identical bundled save replaced the item: id %d -> %d", first.ID, second.ID)
	}
	if after := chunkIDs(t, s.db, second.ID); !slices.Equal(before, after) {
		t.Fatalf("identical bundled save rewrote the chunks: %v -> %v", before, after)
	}
	if got := embedState(t, s.db, before[0]); got != "done" {
		t.Fatalf("embed_state of an untouched chunk changed: %q", got)
	}
	if n := countWhere(t, s.db, `SELECT count(*) FROM content_chunks WHERE item_id = ? AND embed_state = 'pending'`, second.ID); n != len(before)-1 {
		t.Fatalf("pending chunk count changed on identical save: %d, want %d", n, len(before)-1)
	}
	if n := countWhere(t, s.db, `SELECT count(*) FROM content_vectors WHERE chunk_id = ?`, before[0]); n != 1 {
		t.Fatalf("vector of an untouched chunk did not survive: %d rows", n)
	}
	if second.ChunkCount != first.ChunkCount || second.Bytes != first.Bytes || second.Item != first.Item {
		t.Fatalf("returned info changed on identical save: %+v -> %+v", first, second)
	}
}

// TestSaveBundledChangedReplaces checks that any difference from the stored
// bundled item (text, title or chunk count) still replaces the item: the old
// chunk rows are gone with it and the new chunks queue as pending.
func TestSaveBundledChangedReplaces(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		item  func(base Item) Item
		text  func(base string) string
		check func(t *testing.T, s *Store, base, again Info, baseText string)
	}{
		{
			name: "changed text",
			item: func(base Item) Item { return base },
			text: func(base string) string { return base + "\n\nExtra paragraph about page size." },
		},
		{
			name: "changed title only",
			item: func(base Item) Item { base.Title = "Other title"; return base },
			text: func(base string) string { return base },
		},
		{
			name: "changed chunk count",
			item: func(base Item) Item { return base },
			text: func(base string) string { return strings.Repeat("short line\n", 3) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			base := Item{Kind: "help", Ref: "help/style-docx", Title: "DOCX style"}
			baseText := strings.Repeat("DOCX rules about headings and lists.\n\n", 30)
			first, err := s.SaveBundled(ctx, base, baseText)
			if err != nil {
				t.Fatal(err)
			}
			again, err := s.SaveBundled(ctx, tc.item(base), tc.text(baseText))
			if err != nil {
				t.Fatal(err)
			}
			if again.ID == first.ID {
				t.Fatalf("changed bundled save did not replace the item: id %d", again.ID)
			}
			if n := countWhere(t, s.db, `SELECT count(*) FROM content_chunks WHERE item_id = ?`, first.ID); n != 0 {
				t.Fatalf("old chunk rows survived the replace: %d", n)
			}
			if n := countWhere(t, s.db, `SELECT count(*) FROM content_chunks WHERE item_id = ? AND embed_state = 'pending'`, again.ID); n != again.ChunkCount {
				t.Fatalf("new chunks are not all pending: %d of %d", n, again.ChunkCount)
			}
			if _, err := s.Info(ctx, first.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("old item still readable: %v", err)
			}
		})
	}
}

// TestSaveBundledRejectsBadInput checks the argument rules are unchanged on
// the bundled path: invalid items or text are refused and nothing is stored.
func TestSaveBundledRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, it := range []Item{
		{Kind: "", Ref: "help/x"},
		{Kind: "Help", Ref: "help/x"},
		{Kind: "help", Ref: ""},
		{Kind: "help", Ref: "help/x", Title: strings.Repeat("t", 513)},
	} {
		if _, err := s.SaveBundled(ctx, it, "text"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v accepted: %v", it, err)
		}
	}
	if _, err := s.SaveBundled(ctx, Item{Kind: "help", Ref: "help/x"}, "bad \xff text"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid UTF-8 accepted: %v", err)
	}
	if _, err := s.Find(ctx, "help", "help/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused save left an item behind: %v", err)
	}
}

// TestSearchScope is the containment test: a workspace sees its own content
// and global content, never another workspace's, unless asked to look everywhere.
func TestSearchScope(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, it := range []Item{
		{Kind: "result", Ref: "a", Workspace: "work", Thread: "t1"},
		{Kind: "result", Ref: "b", Workspace: "home", Thread: "t2"},
		{Kind: "note", Ref: "c"},
	} {
		if _, err := s.Save(ctx, it, "the tax return is due soon"); err != nil {
			t.Fatal(err)
		}
	}
	refs := func(scope Scope, kinds []string) string {
		hits, err := s.Search(ctx, "tax return", scope, kinds, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.Item.Ref)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		name  string
		scope Scope
		kinds []string
		want  string
	}{
		{"work plus global", Scope{Workspace: "work"}, nil, "a,c"},
		{"home plus global", Scope{Workspace: "home"}, nil, "b,c"},
		{"global only", Scope{}, nil, "c"},
		{"everywhere", Scope{Everywhere: true}, nil, "a,b,c"},
		{"one thread", Scope{Everywhere: true, Thread: "t2"}, nil, "b"},
		{"one kind", Scope{Everywhere: true}, []string{"note"}, "c"},
	} {
		if got := refs(c.scope, c.kinds); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestSearchIsLiteralAndBounded checks that query syntax is not interpreted
// and that bad limits are refused.
func TestSearchIsLiteralAndBounded(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if _, err := s.Save(ctx, Item{Kind: "result", Ref: "r"}, `quoted "text" with NEAR and OR words`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`"text"`, `NEAR OR`, `text*`, `a" OR "b`} {
		if _, err := s.Search(ctx, q, Scope{}, nil, 0, 10); err != nil {
			t.Fatalf("query %q failed: %v", q, err)
		}
	}
	for _, bad := range []func() error{
		func() error { _, err := s.Search(ctx, "   ", Scope{}, nil, 0, 10); return err },
		func() error { _, err := s.Search(ctx, "x", Scope{}, nil, -1, 10); return err },
		func() error { _, err := s.Search(ctx, "x", Scope{}, nil, 0, MaxPage+1); return err },
		func() error {
			_, err := s.Search(ctx, strings.Repeat("x", MaxQueryBytes+1), Scope{}, nil, 0, 10)
			return err
		},
		func() error { _, err := s.Search(ctx, "x", Scope{}, []string{"Bad Kind"}, 0, 10); return err },
	} {
		if err := bad(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("bad search accepted: %v", err)
		}
	}
}

// TestSearchRefPrefixes checks that a scope can keep a search to the items one
// source owns, with the prefix matched as a plain string and not as a pattern.
func TestSearchRefPrefixes(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	for _, ref := range []string{"a/x", "a/y", "ab/x", "a%/x", "b/x"} {
		if _, err := s.Save(ctx, Item{Kind: "note", Ref: ref}, "tax return"); err != nil {
			t.Fatal(err)
		}
	}
	find := func(prefixes ...string) string {
		hits, err := s.Search(ctx, "tax", Scope{Everywhere: true, RefPrefixes: prefixes}, nil, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.Item.Ref)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	if got := find("a/"); got != "a/x,a/y" {
		t.Fatalf("a/: %q", got)
	}
	if got := find("a/", "b/"); got != "a/x,a/y,b/x" {
		t.Fatalf("a/ and b/: %q", got)
	}
	if got := find("a%"); got != "a%/x" {
		t.Fatalf("percent is literal: %q", got)
	}
	for _, bad := range []string{"", "a\xff", "a\x80", "a\x00b"} {
		if _, err := s.Search(ctx, "tax", Scope{Everywhere: true, RefPrefixes: []string{bad}}, nil, 0, 10); !errors.Is(err, ErrInvalid) {
			t.Fatalf("prefix %q: %v", bad, err)
		}
	}
}
