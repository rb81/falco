// Tests for To-do search: keyword over the content store, meaning through an
// injected searcher, the hit shapes (refs, group ids on task hits), bounds,
// and that archived rows leave the index and return on restore.
package todos

import (
	"context"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
)

// fakeSearcher returns a fixed page in both chunk and item mode.
type fakeSearcher struct{ page embed.Page }

func (f fakeSearcher) SearchMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	return f.page, nil
}
func (f fakeSearcher) SearchItemsMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	return f.page, nil
}

// TestSearchKeyword checks the keyword path, hit shapes and archive effects.
func TestSearchKeyword(t *testing.T) {
	ctx := context.Background()
	s, cs := newService(t, "")
	g, err := s.CreateGroup(ctx, "Trip", "packing for Lisbon")
	if err != nil {
		t.Fatal(err)
	}
	t1, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Book flight", Description: "compare prices"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Search(ctx, "flight", 0, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Hits) != 1 || page.Hits[0].ID != t1.ID || page.Hits[0].GroupID != g.ID ||
		page.Hits[0].Ref != taskRef(t1.ID) || page.Mode != embed.ModeKeyword || !page.Untrusted || page.Notice == "" {
		t.Fatalf("task hit: %+v mode=%s", page.Hits, page.Mode)
	}
	page, err = s.Search(ctx, "Lisbon", 0, 10, "keyword")
	if err != nil || len(page.Hits) != 1 || page.Hits[0].ID != g.ID || page.Hits[0].Ref != groupRef(g.ID) || page.Hits[0].GroupID != "" {
		t.Fatalf("group hit: %+v %v", page.Hits, err)
	}
	// Archived rows leave the index; restore brings them back.
	if _, err := s.ArchiveTask(ctx, t1.ID); err != nil {
		t.Fatal(err)
	}
	if page, _ = s.Search(ctx, "flight", 0, 10, ""); len(page.Hits) != 0 {
		t.Fatalf("archived task still searchable: %+v", page.Hits)
	}
	if _, err := s.RestoreTask(ctx, t1.ID); err != nil {
		t.Fatal(err)
	}
	if page, _ = s.Search(ctx, "flight", 0, 10, ""); len(page.Hits) != 1 {
		t.Fatalf("restored task not searchable: %+v", page.Hits)
	}
	if _, err := s.ArchiveGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if page, _ = s.Search(ctx, "Lisbon", 0, 10, ""); len(page.Hits) != 0 {
		t.Fatalf("archived group still searchable: %+v", page.Hits)
	}
	// Bounds are refused.
	if _, err := s.Search(ctx, "x", 0, 0, ""); err == nil {
		t.Fatal("limit 0 must fail")
	}
	if _, err := s.Search(ctx, "x", 0, MaxSearchHits+1, ""); err == nil {
		t.Fatal("oversized limit must fail")
	}
	_ = cs
}

// TestSearchMeaning checks that an injected embedding searcher drives the mode
// and the excerpts.
func TestSearchMeaning(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g, _ := s.CreateGroup(ctx, "Trip", "packing")
	fake := fakeSearcher{page: embed.Page{
		Mode: embed.ModeHybrid,
		Hits: []embed.Hit{{Item: content.Item{Kind: Kind, Ref: groupRef(g.ID), Title: "Trip"},
			Passage: "packing for Lisbon", Via: "meaning"}},
	}}
	s.SetSearcher(fake)
	page, err := s.Search(ctx, "Lisbon", 0, 10, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if page.Mode != embed.ModeHybrid || len(page.Hits) != 1 || page.Hits[0].Excerpt != "packing for Lisbon" || page.Hits[0].Via != "meaning" {
		t.Fatalf("meaning hit: %+v mode=%s", page.Hits, page.Mode)
	}
}
