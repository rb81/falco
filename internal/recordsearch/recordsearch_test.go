// Tests for the agent's record search: only content fields, only eligible
// instances, visibility across workspaces, and untrusted framing.
package recordsearch

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/records"
	"falco/internal/storage"
)

// keywordSearcher answers with the content store's keyword search.
type keywordSearcher struct{ c *content.Store }

func (k keywordSearcher) SearchMode(ctx context.Context, q string, scope content.Scope, kinds []string, offset, limit int, mode string) (embed.Page, error) {
	hits, err := k.c.Search(ctx, q, scope, kinds, offset, limit)
	page := embed.Page{Mode: "keyword"}
	for _, h := range hits {
		page.Hits = append(page.Hits, embed.Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text})
	}

	return page, err
}

// TestSearchIncludesAllEligibleInstances checks searches do not omit instances past 64.
func TestSearchIncludesAllEligibleInstances(t *testing.T) {
	svc, ps, _ := fixture(t)
	ctx := context.Background()
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("account%03d", i)
		if _, err := ps.CreateInstance(ctx, plugins.CreateInstanceInput{ID: id, PluginID: "notes", PluginVersion: "1.0.0", Name: id,
			Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
			t.Fatal(err)
		}
		put(t, ps, id, "", id, map[string]any{"body": "eligibleword"})
	}
	if err := ps.SetEnabled(ctx, "account069", false); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Search(ctx, "", "eligibleword", 0, 100, "keyword")
	if err != nil || len(page.Hits) != 69 {
		t.Fatalf("eligible records: %d hits, %v", len(page.Hits), err)
	}
}

const notesPlugin = `/*
---
id: notes
name: Notes
version: 1.0.0
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log]
records:
  notes:
    fields:
      body: { class: content, type: string }
      secret: { class: data, type: string }
---
*/
export default {};
`

// fixture installs the plugin, creates two instances and returns the service.
func fixture(t *testing.T) (*Service, *plugins.Store, *records.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ps := plugins.NewStore(db, nil, nil)
	rs := records.New(db)
	ps.SetRecords(rs)
	if _, err := ps.InstallBuiltIn(ctx, notesPlugin); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two"} {
		if _, err := ps.CreateInstance(ctx, plugins.CreateInstanceInput{ID: id, PluginID: "notes", PluginVersion: "1.0.0", Name: "Notes " + id,
			Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
			t.Fatal(err)
		}
	}
	return New(ps, keywordSearcher{content.New(db)}), ps, rs
}

// put writes a record for an instance in a workspace through the runtime path.
func put(t *testing.T, ps *plugins.Store, instance, ws, id string, fields map[string]any) {
	t.Helper()
	ctx := records.WithWorkspace(context.Background(), ws)
	call, _, err := ps.RuntimeConfig(ctx, instance)
	if err != nil {
		t.Fatal(err)
	}
	if err := call.Records.Put(ctx, "notes", id, fields); err != nil {
		t.Fatal(err)
	}
}

func TestSearchReturnsContentOnly(t *testing.T) {
	svc, ps, _ := fixture(t)
	ctx := context.Background()
	put(t, ps, "one", "", "n1", map[string]any{"body": "dentist on tuesday", "secret": "walrus-token"})
	page, err := svc.Search(ctx, "", "dentist", 0, 10, "keyword")
	if err != nil || len(page.Hits) != 1 {
		t.Fatalf("search: %+v %v", page, err)
	}
	h := page.Hits[0]
	if h.Plugin != "Notes one" || h.Collection != "notes" || h.RecordID != "n1" || h.Field != "body" || !strings.Contains(h.Excerpt, "dentist") {
		t.Fatalf("hit: %+v", h)
	}
	if !page.Untrusted || page.Notice == "" {
		t.Fatal("results must be marked untrusted")
	}
	page, _ = svc.Search(ctx, "", "walrus", 0, 10, "keyword")
	if len(page.Hits) != 0 {
		t.Fatalf("data field is searchable: %+v", page)
	}
}

func TestSearchAcrossWorkspaces(t *testing.T) {
	svc, _, store := fixture(t)
	ctx := context.Background()
	schema := pluginmeta.Records{"notes": {Fields: map[string]pluginmeta.RecordField{
		"body": {Class: pluginmeta.ClassContentField, Type: pluginmeta.TypeString},
	}}}
	for _, row := range []struct{ instance, workspace, id string }{{"one", "w1", "a"}, {"one", "", "b"}, {"two", "w2", "c"}} {
		bound, err := store.Bind(row.instance, row.workspace, schema)
		if err != nil {
			t.Fatal(err)
		}
		if err := bound.Put(ctx, "notes", row.id, map[string]any{"body": "alpha plan"}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(ws string) string {
		page, err := svc.Search(ctx, ws, "alpha", 0, 10, "keyword")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range page.Hits {
			out = append(out, h.RecordID)
		}
		return strings.Join(out, ",")
	}
	for _, workspace := range []string{"w1", "", "w3"} {
		got := ids(workspace)
		for _, id := range []string{"a", "b", "c"} {
			if !strings.Contains(","+got+",", ","+id+",") {
				t.Fatalf("%q sees %q; missing %q", workspace, got, id)
			}
		}
	}
}

func TestIneligibleInstancesAreNotSearched(t *testing.T) {
	svc, ps, _ := fixture(t)
	ctx := context.Background()
	put(t, ps, "one", "", "a", map[string]any{"body": "gamma text"})
	if !svc.Available(ctx) {
		t.Fatal("tool should be available")
	}
	if err := ps.SetEnabled(ctx, "one", false); err != nil {
		t.Fatal(err)
	}
	page, _ := svc.Search(ctx, "", "gamma", 0, 10, "keyword")
	if len(page.Hits) != 0 {
		t.Fatalf("disabled instance searched: %+v", page)
	}
	if err := ps.SetEnabled(ctx, "two", false); err != nil {
		t.Fatal(err)
	}
	if svc.Available(ctx) {
		t.Fatal("tool should be hidden when nothing is searchable")
	}
}
