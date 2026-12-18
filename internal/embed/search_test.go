// This file tests hybrid search: meaning finds what words miss, keywords still
// work, scope is enforced for vectors too, and every failure falls back to
// keyword search with a note.
package embed

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"falco/internal/content"
)

// searchFixture saves three notes in two workspaces, embeds them with a
// topic-based stand-in and returns the service.
func searchFixture(t *testing.T) (*Service, *stubEngine) {
	t.Helper()
	ctx := context.Background()
	s, store, eng := fixture(t)
	eng.topics = map[string]int{"invoice": 1, "pay": 1, "bill": 1, "hiking": 2, "trail": 2, "password": 3}
	for _, it := range []struct{ ref, ws, text string }{
		{"a", "", "The invoice is due on 14 January."},
		{"b", "alpha", "The hiking trail is twelve kilometres."},
		{"c", "beta", "Reset the password in settings; the invoice for beta is separate."},
	} {
		if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: it.ref, Workspace: it.ws}, it.text); err != nil {
			t.Fatal(err)
		}

	}

	drain(t, s)
	return s, eng
}

// TestSearchDeepPages checks all search modes can page beyond 400 without repeats.
func TestSearchDeepPages(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	eng.topics = map[string]int{"needle": 1, "accent": 2}
	for i := 0; i < 425; i++ {
		text := strings.Repeat("needle ", i%5+1)
		if i%2 == 0 {
			text += "accent"
		}
		if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: fmt.Sprintf("n%03d", i)}, text); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, s)
	for _, mode := range []string{ModeKeyword, ModeMeaning, ModeHybrid, ModeAuto} {
		t.Run(mode, func(t *testing.T) {
			seen := map[string]bool{}
			for offset := 0; offset < 425; offset += 100 {
				p, err := s.SearchMode(ctx, "needle", content.Scope{}, nil, offset, 100, mode)
				if err != nil || len(p.Hits) != min(100, 425-offset) || p.More != (offset+100 < 425) {
					t.Fatalf("offset %d: %d hits, more %v, %v", offset, len(p.Hits), p.More, err)
				}
				for _, h := range p.Hits {
					if seen[h.Item.Ref] {
						t.Fatalf("duplicate %q at offset %d", h.Item.Ref, offset)
					}
					seen[h.Item.Ref] = true
				}
			}
		})
	}
	page, err := s.SearchMode(ctx, "needle", content.Scope{}, nil, math.MaxInt, 100, ModeKeyword)
	if err != nil || len(page.Hits) != 0 || page.More {
		t.Fatalf("large offset: %+v, %v", page, err)
	}
}

// TestSearchDeepContinuation checks more remains true across the former cap.
func TestSearchDeepContinuation(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	for i := 0; i < 405; i++ {
		if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: fmt.Sprintf("n%03d", i)}, "needle"); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.SearchMode(ctx, "needle", content.Scope{}, nil, 390, 20, ModeKeyword)
	if err != nil || len(page.Hits) != 15 || page.More {
		t.Fatalf("last page: %d hits, more %v, %v", len(page.Hits), page.More, err)
	}
	page, err = s.SearchMode(ctx, "needle", content.Scope{}, nil, 399, 1, ModeKeyword)
	if err != nil || len(page.Hits) != 1 || !page.More {
		t.Fatalf("continuation beyond 400: %+v, %v", page, err)
	}
}

// TestSearchItemsPagesByItem checks grouping happens before paging and leaves
// keyword and ungrouped searches unchanged.
func TestSearchItemsPagesByItem(t *testing.T) {
	ctx := context.Background()
	s, _, eng := fixture(t)
	eng.topics = map[string]int{"needle": 1}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ ref, workspace, text string }{
		{"many", "", strings.Repeat("needle ", 120)},
		{"next", "", "needle next"},
		{"outside", "other", "needle outside scope"},
	} {
		if _, err := content.SaveTx(ctx, tx, content.Item{Kind: "note", Ref: row.ref, Workspace: row.workspace}, row.text, content.Options{ChunkBytes: 16}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	for _, mode := range []string{ModeMeaning, ModeHybrid, ModeAuto} {
		first, err := s.SearchItemsMode(ctx, "needle", content.Scope{}, nil, 0, 1, mode)
		if err != nil || len(first.Hits) != 1 || first.Hits[0].Item.Ref != "many" || !first.More {
			t.Fatalf("%s first: %+v %v", mode, first, err)
		}
		second, err := s.SearchItemsMode(ctx, "needle", content.Scope{}, nil, 1, 1, mode)
		if err != nil || len(second.Hits) != 1 || second.Hits[0].Item.Ref != "next" || second.More {
			t.Fatalf("%s second: %+v %v", mode, second, err)
		}
	}
	keyword, err := s.SearchItemsMode(ctx, "needle", content.Scope{}, nil, 0, 2, ModeKeyword)
	if err != nil || len(keyword.Hits) != 2 || keyword.Hits[0].Item.Ref != "many" || keyword.Hits[1].Item.Ref != "many" {
		t.Fatalf("keyword grouping changed: %+v %v", keyword, err)
	}
	ungrouped, err := s.SearchMode(ctx, "needle", content.Scope{}, nil, 0, 2, ModeMeaning)
	if err != nil || len(ungrouped.Hits) != 2 || ungrouped.Hits[0].Item.Ref != "many" || ungrouped.Hits[1].Item.Ref != "many" {
		t.Fatalf("chunk search changed: %+v %v", ungrouped, err)
	}
	if _, err := s.Configure(ctx, Update{Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	fallback, err := s.SearchItemsMode(ctx, "needle", content.Scope{}, nil, 0, 2, ModeMeaning)
	if err != nil || fallback.Mode != ModeKeyword || len(fallback.Hits) != 2 ||
		fallback.Hits[0].Item.Ref != "many" || fallback.Hits[1].Item.Ref != "many" {
		t.Fatalf("keyword fallback was grouped: %+v %v", fallback, err)
	}
}

// TestMeaningSearchAppliesLargeScopes checks vector and hybrid searches use all eligible prefixes and the result origin filter.
func TestMeaningSearchAppliesLargeScopes(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	var prefixes []string
	for i := 0; i < 70; i++ {
		prefixes = append(prefixes, fmt.Sprintf("account%03d/", i))
	}
	for _, row := range []struct{ ref, task string }{
		{"account069/a", "upload:file"}, {"account069/b", "worker"}, {"excluded/c", "upload:file"},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
			VALUES (?, ?, 'test', 'd', 1, 1, 0, 0)`, row.ref, row.task); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Save(ctx, content.Item{Kind: "result", Ref: row.ref}, "needle"); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, s)
	for _, mode := range []string{ModeMeaning, ModeHybrid} {
		for _, tc := range []struct {
			exclude bool
			want    string
		}{{false, "account069/a"}, {true, "account069/b"}} {
			scope := content.Scope{Everywhere: true, RefPrefixes: prefixes, ResultTaskPrefix: "upload:", ExcludeResultTaskPrefix: tc.exclude}
			page, err := s.SearchMode(ctx, "needle", scope, []string{"result"}, 0, 10, mode)
			if err != nil || len(page.Hits) != 1 || page.Hits[0].Item.Ref != tc.want {
				t.Fatalf("%s exclude=%v: %+v, %v", mode, tc.exclude, page.Hits, err)
			}
		}
	}
}

// refs lists the item refs of a page, in order.
func refs(p Page) []string {
	var out []string
	for _, h := range p.Hits {
		out = append(out, h.Item.Ref)
	}
	return out
}

// TestSearchFindsByMeaning checks a question with no word in common with the
// passage still finds it, and that a keyword match is marked as both.
func TestSearchFindsByMeaning(t *testing.T) {
	ctx := context.Background()
	s, _ := searchFixture(t)
	p, err := s.Search(ctx, "when do I pay the bill", content.Scope{}, nil, 0, 5)
	if err != nil || p.Mode != "hybrid" || len(p.Hits) == 0 || p.Hits[0].Item.Ref != "a" || p.Hits[0].Via != "meaning" {
		t.Fatalf("meaning: %+v, %v", p, err)
	}
	p, err = s.Search(ctx, "invoice", content.Scope{}, nil, 0, 5)
	if err != nil || len(p.Hits) == 0 || p.Hits[0].Item.Ref != "a" || p.Hits[0].Via != "both" {
		t.Fatalf("both: %+v, %v", p, err)
	}
}

// TestSearchScope checks that vectors obey the same scope as keywords.
func TestSearchScope(t *testing.T) {
	ctx := context.Background()
	s, _ := searchFixture(t)
	p, _ := s.Search(ctx, "walk the hiking trail", content.Scope{}, nil, 0, 5)
	for _, h := range p.Hits {
		if h.Item.Workspace != "" {
			t.Fatalf("a workspace item leaked into global scope: %v", refs(p))
		}
	}
	p, _ = s.Search(ctx, "walk the hiking trail", content.Scope{Workspace: "alpha"}, nil, 0, 5)
	if len(p.Hits) == 0 || p.Hits[0].Item.Ref != "b" {
		t.Fatalf("alpha: %v", refs(p))
	}
	for _, h := range p.Hits {
		if h.Item.Workspace == "beta" {
			t.Fatal("beta leaked into alpha")
		}
	}
	p, _ = s.Search(ctx, "pay the bill", content.Scope{Everywhere: true}, []string{"note"}, 0, 5)
	if len(p.Hits) != 3 || p.Hits[2].Item.Ref != "b" {
		t.Fatalf("everywhere: %v", refs(p))
	}
}

// TestSearchFallsBack checks keyword results and a note when the engine fails,
// no note when embeddings are off, and that paging works.
func TestSearchFallsBack(t *testing.T) {
	ctx := context.Background()
	s, eng := searchFixture(t)
	eng.fail = errors.New("engine down: /secret/path")
	p, err := s.Search(ctx, "invoice", content.Scope{Everywhere: true}, nil, 0, 5)
	if err != nil || p.Mode != "keyword" || p.Note != unavailable || len(p.Hits) != 2 {
		t.Fatalf("engine down: %+v, %v", p, err)
	}
	eng.fail = nil
	if _, err := s.Configure(ctx, Update{Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	p, err = s.Search(ctx, "invoice", content.Scope{Everywhere: true}, nil, 0, 1)
	if err != nil || p.Mode != "keyword" || p.Note != "" || len(p.Hits) != 1 || !p.More {
		t.Fatalf("off: %+v, %v", p, err)
	}
	if _, err := s.Search(ctx, "invoice", content.Scope{}, nil, 0, 0); !errors.Is(err, content.ErrInvalid) {
		t.Fatalf("bad page: %v", err)
	}
}

// TestSearchModes checks that auto uses meaning alone when it is ready, that
// keyword never calls the engine, that meaning falls back with a note, and
// that an unknown mode is refused.
func TestSearchModes(t *testing.T) {
	ctx := context.Background()
	s, eng := searchFixture(t)
	scope := content.Scope{Everywhere: true}
	p, err := s.SearchMode(ctx, "when do I pay the bill", scope, nil, 0, 5, "")
	if err != nil || p.Mode != ModeMeaning || len(p.Hits) == 0 || p.Hits[0].Item.Ref != "a" {
		t.Fatalf("auto: %+v, %v", p, err)
	}
	eng.fail = errors.New("engine must not be called")
	p, err = s.SearchMode(ctx, "invoice", scope, nil, 0, 5, ModeKeyword)
	if err != nil || p.Mode != "keyword" || p.Note != "" || len(p.Hits) != 2 {
		t.Fatalf("keyword: %+v, %v", p, err)
	}
	p, err = s.SearchMode(ctx, "invoice", scope, nil, 0, 5, ModeMeaning)
	if err != nil || p.Mode != "keyword" || p.Note != unavailable || len(p.Hits) != 2 {
		t.Fatalf("meaning fallback: %+v, %v", p, err)
	}
	if _, err := s.SearchMode(ctx, "invoice", scope, nil, 0, 5, "fuzzy"); !errors.Is(err, content.ErrInvalid) {
		t.Fatalf("bad mode: %v", err)
	}
}

// TestMeaningStatus checks the three states: building while chunks wait, ready
// once the queue is empty, and off when embeddings are switched off.
func TestMeaningStatus(t *testing.T) {
	ctx := context.Background()
	s, _, _ := fixture(t)
	store := s.content
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "x"}, "a waiting note"); err != nil {
		t.Fatal(err)
	}
	if got := s.MeaningStatus(ctx); got.State != MeaningBuilding || got.Pending != 1 {
		t.Fatalf("building: %+v", got)
	}
	drain(t, s)
	if got := s.MeaningStatus(ctx); got.State != MeaningReady || got.Pending != 0 {
		t.Fatalf("ready: %+v", got)
	}
	if _, err := s.Configure(ctx, Update{Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if got := s.MeaningStatus(ctx); got.State != MeaningOff {
		t.Fatalf("off: %+v", got)
	}
}

// TestLongChunkKeepsOneVectorPerPiece checks that all of a long chunk is
// embedded, one vector per piece, and that a passage at the very end is found
// by meaning even though the start of the chunk says nothing about it.
func TestLongChunkKeepsOneVectorPerPiece(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	eng.topics = map[string]int{"invoice": 1, "pay": 1, "bill": 1, "hiking": 2}
	long := strings.Repeat("Notes about hiking and weather. ", 160) + "\n\nThe invoice is due on 14 January."
	// One 8000-byte chunk, as worker results use, so it holds several pieces.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := content.SaveTx(ctx, tx, content.Item{Kind: "note", Ref: "long"}, long, content.Options{ChunkBytes: 8000}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = store
	drain(t, s)
	var chunks, vectors int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM content_chunks), (SELECT count(*) FROM content_vectors)`).Scan(&chunks, &vectors); err != nil {
		t.Fatal(err)
	}
	if want := len(splitPieces(long, pieceBytes, maxEmbedBytes)); chunks != 1 || vectors != want || want < 3 {
		t.Fatalf("chunks %d, vectors %d, want %d pieces", chunks, vectors, want)
	}
	p, err := s.Search(ctx, "when must I pay the bill", content.Scope{}, nil, 0, 5)
	if err != nil || len(p.Hits) != 1 || p.Hits[0].Via != "meaning" ||
		!strings.Contains(p.Hits[0].Passage, "invoice") || !p.Hits[0].PassageTruncated {
		t.Fatalf("late passage not found by meaning: %+v, %v", p, err)
	}
	if _, _, err := MatchedPiece(long, vectors); err == nil {
		t.Fatal("an invalid vector piece was accepted")
	}
}
