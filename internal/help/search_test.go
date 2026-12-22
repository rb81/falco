// Tests for the help center's shared search and read operations: keyword
// matching over help/ IDs only, ranking, limits, and line-paged reads with
// the prefix guard that keeps plugin skills out.
package help

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/skills"
	"falco/internal/storage"
)

func seededStore(t *testing.T) *skills.Store {
	t.Helper()
	ctx := context.Background()
	s, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	// A co-resident plugin skill must never match or be readable.
	if err := s.SeedBundle(ctx, []skills.CoreSkill{{ID: "caldav", Version: "1", Text: "calendar rules about pptx tables"}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSearchFindsAndRanks(t *testing.T) {
	ctx := context.Background()
	s := seededStore(t)
	hits, more, err := Search(ctx, s, "pptx tables columns", 10)
	if err != nil {
		t.Fatal(err)
	}
	if more {
		t.Fatal("more with only a handful of help files")
	}
	found := false
	for _, h := range hits {
		if h.ID == "help/style-pptx" {
			found = true
			if h.Title == "" || len(h.Lines) == 0 {
				t.Fatalf("hit missing title/excerpt: %+v", h)
			}
		}
	}
	if !found {
		t.Fatalf("help/style-pptx not in hits: %+v", hits)
	}
	// A query only the pptx guide answers ranks it first.
	hits, _, err = Search(ctx, s, "slide overflow refused", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].ID != "help/style-pptx" {
		t.Fatalf("top hit = %+v, want help/style-pptx", hits)
	}
	for _, h := range hits {
		if h.ID == "caldav" {
			t.Fatal("plugin skill matched help search")
		}
	}
	// Limit and empty query.
	if _, _, err := Search(ctx, s, "style", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Search(ctx, s, "   ", 5); err == nil {
		t.Fatal("empty query accepted")
	}
	if _, _, err := Search(ctx, s, "style", 0); err == nil {
		t.Fatal("zero limit accepted")
	}
}

func TestReadPagesAndGuards(t *testing.T) {
	ctx := context.Background()
	s := seededStore(t)
	page, err := Read(ctx, s, "help/style-pptx", 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if page.TotalLines < 5 || len(page.Lines) != 5 || page.Lines[0].Line != 1 || page.Lines[0].Text == "" {
		t.Fatalf("bad first page: %+v", page)
	}
	// Defaults and clamping at the end.
	last, err := Read(ctx, s, "help/style-pptx", page.TotalLines-2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Lines) != 3 {
		t.Fatalf("clamped page = %d lines, want 3", len(last.Lines))
	}
	// Guards: prefix, not found, bad page.
	if _, err := Read(ctx, s, "caldav", 1, 10); err == nil || !strings.Contains(err.Error(), Prefix) {
		t.Fatalf("plugin skill readable: %v", err)
	}
	if _, err := Read(ctx, s, "help/nope", 1, 10); err == nil {
		t.Fatal("missing help file accepted")
	}
	if _, err := Read(ctx, s, "help/style-pptx", 1, MaxReadLines+1); err == nil {
		t.Fatal("over-limit count accepted")
	}
	if _, err := Read(ctx, s, "help/style-pptx", page.TotalLines+1, 10); err == nil {
		t.Fatal("start past the end accepted")
	}
}

// TestReadErrorSentinels checks the exported sentinels wrap the read errors a
// caller can cause with its own arguments: an unknown or non-help id is
// ErrNotFound, and a page range outside the file is ErrInvalidPage. Callers
// can match the sentinels with errors.Is and report the human-readable
// message as plain feedback instead of failing a run.
func TestReadErrorSentinels(t *testing.T) {
	ctx := context.Background()
	s := seededStore(t)
	page, err := Read(ctx, s, "help/style-pptx", 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Unknown id and non-help id are both "no such help file".
	if _, err := Read(ctx, s, "help/nope", 1, 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id = %v, want ErrNotFound", err)
	}
	if _, err := Read(ctx, s, "caldav", 1, 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("non-help id = %v, want ErrNotFound", err)
	}
	if _, err := Read(ctx, s, "help/"+strings.Repeat("x", skills.MaxIDBytes+1), 1, 10); !errors.Is(err, ErrInvalidPage) {
		t.Errorf("over-long id = %v, want ErrInvalidPage", err)
	}
	// A start past the end and out-of-range page arguments are invalid pages.
	if _, err := Read(ctx, s, "help/style-pptx", page.TotalLines+1, 10); !errors.Is(err, ErrInvalidPage) {
		t.Errorf("start past the end = %v, want ErrInvalidPage", err)
	}
	if _, err := Read(ctx, s, "help/style-pptx", 1, MaxReadLines+1); !errors.Is(err, ErrInvalidPage) {
		t.Errorf("over-limit count = %v, want ErrInvalidPage", err)
	}
	if _, err := Read(ctx, s, "help/style-pptx", -1, 10); !errors.Is(err, ErrInvalidPage) {
		t.Errorf("negative start = %v, want ErrInvalidPage", err)
	}
	// The messages stay human-readable and name the id.
	if _, err := Read(ctx, s, "help/nope", 1, 10); err == nil || !strings.Contains(err.Error(), "help/nope") {
		t.Errorf("missing id message lost the id: %v", err)
	}
}

// fakeMeaning is a MeaningSearcher that returns fixed chunk IDs and records
// that it was called.
type fakeMeaning struct {
	ids   []int64
	note  string
	calls int
}

func (f *fakeMeaning) MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error) {
	f.calls++
	return f.ids, f.note, nil
}

// seededPair seeds the help center into both stores.
func seededPair(t *testing.T) (*skills.Store, *content.Store) {
	t.Helper()
	ctx := context.Background()
	s, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := content.New(db)
	if err := Seed(ctx, s, c); err != nil {
		t.Fatal(err)
	}
	return s, c
}

// TestSearchAllHybrid checks meaning hits come first in ranked order, keyword
// hits fill in files meaning did not return, and no file appears twice.
func TestSearchAllHybrid(t *testing.T) {
	ctx := context.Background()
	s, c := seededPair(t)
	// Real chunk IDs of the pptx guide, as the embed service would rank them.
	ids, err := c.SearchChunkIDs(ctx, "pptx tables", content.Scope{Everywhere: true}, []string{Kind})
	if err != nil || len(ids) == 0 {
		t.Fatalf("chunk ids: %v %v", ids, err)
	}
	m := &fakeMeaning{ids: ids, note: "meaning index ready"}
	hits, more, mode, note, err := SearchAll(ctx, s, c, m, "pptx tables columns", 10, "hybrid")
	if err != nil {
		t.Fatal(err)
	}
	if m.calls != 1 {
		t.Fatalf("meaning called %d times", m.calls)
	}
	if mode != "hybrid" || note != "meaning index ready" || more {
		t.Fatalf("mode %q note %q more %v", mode, note, more)
	}
	if len(hits) == 0 || hits[0].ID != "help/style-pptx" {
		t.Fatalf("meaning hit not first: %#v", hits)
	}
	seen := map[string]bool{}
	for _, h := range hits {
		if seen[h.ID] {
			t.Fatalf("duplicate hit %s", h.ID)
		}
		seen[h.ID] = true
		if !strings.HasPrefix(h.ID, Prefix) {
			t.Fatalf("non-help id leaked: %s", h.ID)
		}
	}
}

// TestSearchAllModes checks keyword mode never calls the meaning searcher,
// meaning mode returns only meaning hits, and a nil searcher degrades to
// keyword with no note.
func TestSearchAllModes(t *testing.T) {
	ctx := context.Background()
	s, c := seededPair(t)
	// "pdf/ua" occurs only in the PDF style guide, so the ranked chunk IDs
	// lead with that file.
	ids, err := c.SearchChunkIDs(ctx, "pdf/ua", content.Scope{Everywhere: true}, []string{Kind})
	if err != nil || len(ids) == 0 {
		t.Fatal(err)
	}
	m := &fakeMeaning{ids: ids}
	hits, _, mode, note, err := SearchAll(ctx, s, c, m, "pdf tables", 10, "keyword")
	if err != nil || mode != "keyword" || note != "" || m.calls != 0 || len(hits) == 0 {
		t.Fatalf("keyword mode: hits %d mode %q note %q calls %d err %v", len(hits), mode, note, m.calls, err)
	}
	hits, _, mode, _, err = SearchAll(ctx, s, c, m, "pdf tables", 10, "meaning")
	if err != nil || mode != "meaning" || len(hits) == 0 || hits[0].ID != "help/style-pdf" {
		t.Fatalf("meaning mode: %#v %q %v", hits, mode, err)
	}
	// Meaning asked for but nothing indexed yet: fall back to keyword.
	empty := &fakeMeaning{ids: nil, note: "still being built"}
	hits, _, mode, note, err = SearchAll(ctx, s, c, empty, "pdf tables", 10, "meaning")
	if err != nil || mode != "keyword" || note != "still being built" || len(hits) == 0 {
		t.Fatalf("empty meaning: hits %d mode %q note %q err %v", len(hits), mode, note, err)
	}
	// No meaning searcher at all: keyword only, no note.
	hits, _, mode, note, err = SearchAll(ctx, s, c, nil, "pdf tables", 10, "hybrid")
	if err != nil || mode != "keyword" || note != "" || len(hits) == 0 {
		t.Fatalf("nil searcher: hits %d mode %q note %q err %v", len(hits), mode, note, err)
	}
}

// TestSearchAllMeaningFallsBackWhenNoChunkResolves checks that when the meaning
// searcher ranks chunks but none of them resolve to a help item, a
// meaning-mode search falls back to the keyword hits instead of returning
// nothing while mislabeling the mode.
func TestSearchAllMeaningFallsBackWhenNoChunkResolves(t *testing.T) {
	ctx := context.Background()
	s, c := seededPair(t)
	// Chunk ids that exist in no store: vectors ranked something the content
	// store cannot resolve to a help file.
	bogus := &fakeMeaning{ids: []int64{1 << 40, 1 << 41}, note: "meaning index ready"}
	hits, more, mode, note, err := SearchAll(ctx, s, c, bogus, "pdf tables", 10, "meaning")
	if err != nil {
		t.Fatal(err)
	}
	if mode != "keyword" || note != "meaning index ready" {
		t.Fatalf("meaning mode: mode %q note %q", mode, note)
	}
	if len(hits) == 0 || more {
		t.Fatalf("keyword hits discarded in meaning mode: %#v more=%v", hits, more)
	}
	for _, h := range hits {
		if !strings.HasPrefix(h.ID, Prefix) {
			t.Fatalf("non-help id leaked: %s", h.ID)
		}
	}
	// Hybrid mode behaves the same way.
	hits, _, mode, _, err = SearchAll(ctx, s, c, bogus, "pdf tables", 10, "hybrid")
	if err != nil || mode != "keyword" || len(hits) == 0 {
		t.Fatalf("hybrid fallback: %#v mode %q err %v", hits, mode, err)
	}
}
