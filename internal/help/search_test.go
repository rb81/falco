// Tests for the help center's shared search and read operations: keyword
// matching over help/ IDs only, ranking, limits, and line-paged reads with
// the prefix guard that keeps plugin skills out.
package help

import (
	"context"
	"strings"
	"testing"

	"falco/internal/skills"
)

func seededStore(t *testing.T) *skills.Store {
	t.Helper()
	ctx := context.Background()
	s, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, s); err != nil {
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
