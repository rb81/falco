// Tests for the content store: chunking, saving and replacing, reading,
// deleting, keyword search and the scope rules that keep workspaces apart.
package content

import (
	"context"
	"errors"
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
