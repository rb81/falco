// Tests the bundled help files: the fixed ID list, and that Seed writes every
// file into a skills store within the store's limits, idempotently, without
// touching skills that are not help files.
package help

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"falco/internal/content"
	"falco/internal/skills"
	"falco/internal/storage"
)

// TestIDs checks the exact set of bundled help IDs.
func TestIDs(t *testing.T) {
	want := []string{
		"help/help-center",
		"help/style-docx",
		"help/style-pdf",
		"help/style-pptx",
		"help/style-xlsx",
		"help/tools-document-create",
		"help/tools-file-lines",
	}
	got := IDs()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("IDs: got %v, want %v", got, want)
	}
}

// TestSeed checks every bundled file is seeded under its ID with the bundle
// version, is valid bounded UTF-8, and that seeding twice changes nothing.
func TestSeed(t *testing.T) {
	ctx := context.Background()
	store, err := skills.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// An unrelated plugin skill in the same store must stay untouched.
	if err := store.SeedBundle(ctx, []skills.CoreSkill{{ID: "weather", Version: "1", Text: "plugin skill"}}); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := content.New(db)
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(IDs())+1 {
		t.Fatalf("listed %d skills, want %d help files plus the plugin skill", len(list), len(IDs()))
	}
	for _, id := range IDs() {
		skill, err := store.Get(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if skill.Core.Version != Version {
			t.Errorf("%s version: %q", id, skill.Core.Version)
		}
		if !strings.HasPrefix(skill.Core.Text, "# ") {
			t.Errorf("%s does not start with a title heading", id)
		}
		if !utf8.ValidString(skill.Core.Text) || len(skill.Core.Text) > skills.MaxCoreBytes ||
			strings.TrimSpace(skill.Core.Text) == "" {
			t.Errorf("%s is not valid bounded UTF-8 text", id)
		}
		if len(skill.Core.Text) > 8<<10 {
			t.Errorf("%s is %d bytes; help files stay a few KiB", id, len(skill.Core.Text))
		}
	}
	if skill, err := store.Get(ctx, "weather"); err != nil || skill.Core.Text != "plugin skill" {
		t.Fatalf("plugin skill changed: %#v %v", skill, err)
	}
	// Every file is also in the content store under the reserved kind, with
	// chunks ready for the embedding queue.
	for _, id := range IDs() {
		found, err := c.Find(ctx, Kind, id)
		if err != nil {
			t.Fatalf("content find %s: %v", id, err)
		}
		info, err := c.Info(ctx, found.ID)
		if err != nil || info.ChunkCount == 0 || info.Item.Kind != Kind || info.Item.Ref != id {
			t.Fatalf("content item %s: %#v %v", id, info, err)
		}
	}
	// Repeated seeding is safe and keeps preferences.
	if err := store.SetPreferences(ctx, IDs()[0], "prefer short answers"); err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	if hits, _ := c.Search(ctx, "style", content.Scope{Everywhere: true}, []string{Kind}, 0, 100); len(hits) == 0 {
		t.Fatal("reseeded help files are not in the content search index")
	}
	skill, err := store.Get(ctx, IDs()[0])
	if err != nil || skill.Preferences != "prefer short answers" {
		t.Fatalf("reseed lost preferences: %#v %v", skill, err)
	}
}
