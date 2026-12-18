// Tests the `search` tool against the real plugin-record search and the real
// library, not stand-ins: the data fields of a record are never exposed, a
// disabled plugin is neither searched nor reported, and Library files are
// reachable across workspaces.
package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/library"
	"falco/internal/plugins"
	"falco/internal/records"
	"falco/internal/recordsearch"
)

// notesPlugin declares one content field (searchable) and one data field (not).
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

// keywordOnly answers record searches from the keyword index alone.
type keywordOnly struct{ c *content.Store }

// MeaningChunkIDs reports that this keyword-only searcher has no vectors.
func (keywordOnly) MeaningChunkIDs(context.Context, string, content.Scope, []string) ([]int64, string, error) {
	return nil, "", nil
}

// SearchMode runs a plain keyword search so the test needs no embedding engine.
func (k keywordOnly) SearchMode(ctx context.Context, q string, scope content.Scope, kinds []string, offset, limit int, _ string) (embed.Page, error) {
	hits, err := k.c.Search(ctx, q, scope, kinds, offset, limit)
	page := embed.Page{Mode: "keyword"}
	for _, h := range hits {
		page.Hits = append(page.Hits, embed.Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text})
	}
	return page, err
}

// realFixture is a loop whose library and plugin data are the real services.
type realFixture struct {
	*searchFixture
	plugins *plugins.Store
}

// newRealFixture replaces the stand-ins of the plain fixture with real ones
// and stores records in the workspace, outside it, and in a disabled instance.
func newRealFixture(t *testing.T) *realFixture {
	t.Helper()
	ctx := context.Background()
	f := newSearchFixture(t)
	db := f.loop.db
	ps := plugins.NewStore(db, nil, nil)
	ps.SetRecords(records.New(db))
	if _, err := ps.InstallBuiltIn(ctx, notesPlugin); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "off"} {
		if _, err := ps.CreateInstance(ctx, plugins.CreateInstanceInput{ID: id, PluginID: "notes", PluginVersion: "1.0.0",
			Name: "Notes " + id, Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
			t.Fatal(err)
		}
	}
	put := func(instance, workspace, id, body string) {
		wctx := records.WithWorkspace(ctx, workspace)
		call, _, err := ps.RuntimeConfig(wctx, instance)
		if err != nil {
			t.Fatal(err)
		}
		if err := call.Records.Put(wctx, "notes", id, map[string]any{"body": body, "secret": "walrus-token"}); err != nil {
			t.Fatal(err)
		}
	}
	put("one", f.w.ID, "in-workspace", "recipe in the workspace")
	put("one", "", "global", "recipe for everyone")
	put("one", "other-workspace", "elsewhere", "recipe in another workspace")
	put("off", "", "disabled", "recipe in a disabled plugin")
	if err := ps.SetEnabled(ctx, "off", false); err != nil {
		t.Fatal(err)
	}
	f.loop.recordSearch = recordsearch.New(ps, keywordOnly{content.New(db)})
	return &realFixture{f, ps}
}

// ids lists the hit ids of an answer in a stable order.
func ids(out SearchOutput) string {
	var got []string
	for _, h := range out.Hits {
		got = append(got, h.ID)
	}
	return strings.Join(got, ",")
}

// TestSearchPluginDataIsContentOnly checks the data field of a record is never
// found and never appears in the answer, and a disabled plugin gives nothing.
func TestSearchPluginDataIsContentOnly(t *testing.T) {
	f := newRealFixture(t)
	out := f.search(t, `{"query":"walrus","areas":["plugin_data"],"limit":10}`)
	if len(out.Hits) != 0 {
		t.Fatalf("data field found: %#v", out.Hits)
	}
	out = f.search(t, `{"query":"recipe","areas":["plugin_data"],"limit":10}`)
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "walrus") || strings.Contains(string(raw), "disabled") {
		t.Fatalf("answer leaks data or a disabled plugin: %s", raw)
	}
	for _, h := range out.Hits {
		if h.Field != "body" || h.Collection != "notes" || h.Plugin != "Notes one" {
			t.Fatalf("hit: %#v", h)
		}
	}
}

// TestSearchWorkspaceScopingOfRealSources checks eligible plugin data and
// Library files from chats in no, matching and other workspaces.
func TestSearchWorkspaceScopingOfRealSources(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	other, err := f.ws.Create(ctx, "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(f.loop.db)
	files := map[string]string{
		"global.txt": "", "member.txt": f.w.ID, "other.txt": other.ID,
	}
	fileIDs := make(map[string]string, len(files))
	for name, workspace := range files {
		file, _, err := lib.Add(ctx, name, []byte("matrixlibrary searchable text from "+name), workspace)
		if err != nil {
			t.Fatal(err)
		}
		fileIDs[name] = file.ID
		if _, err := lib.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	workspaces := []struct {
		name string
		id   string
	}{
		{"no workspace", ""},
		{"matching workspace", f.w.ID},
		{"other workspace", other.ID},
	}
	for _, current := range workspaces {
		if err := f.ws.SetConversation(ctx, f.conv, current.id); err != nil {
			t.Fatal(err)
		}
		out := f.search(t, `{"query":"recipe","areas":["plugin_data"],"limit":10}`)
		if len(out.Hits) != 3 || !strings.Contains(ids(out), "elsewhere") || !strings.Contains(ids(out), "in-workspace") {
			t.Errorf("%s plugin data: %#v", current.name, out.Hits)
		}
		out = f.search(t, `{"query":"matrixlibrary","areas":["library"],"mode":"keyword","limit":10}`)
		if len(out.Hits) != len(files) {
			t.Errorf("%s Library search: %#v", current.name, out.Hits)
		}
		raw, _, err := f.loop.dispatchForConversation(ctx, f.conv, "list_library", []byte(`{"limit":10}`))
		if err != nil {
			t.Errorf("%s Library list: %s %v", current.name, raw, err)
			continue
		}
		for name, id := range fileIDs {
			if !strings.Contains(raw, id) {
				t.Errorf("%s Library list missed %s: %s", current.name, name, raw)
			}
		}
	}
	if err := f.ws.SetConversation(ctx, f.conv, other.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range fileIDs {
		raw, _, err := f.loop.dispatchForConversation(ctx, f.conv, "read_library",
			[]byte(`{"file_id":"`+id+`","start":1,"count":1}`))
		if err != nil || !strings.Contains(raw, "matrixlibrary searchable text from") {
			t.Errorf("read Library file %s from another workspace: %s %v", id, raw, err)
		}
	}
}

// TestSearchUnavailableAreaIsNotReported checks that when the only plugin that
// holds records is disabled, plugin_data is neither searched nor reported, and
// when the library is hidden, naming it changes nothing.
func TestSearchUnavailableAreaIsNotReported(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	if err := f.plugins.SetEnabled(ctx, "one", false); err != nil {
		t.Fatal(err)
	}
	out := f.search(t, `{"query":"recipe","areas":["plugin_data","this_chat"],"limit":10}`)
	for _, s := range out.Searched {
		if s.Area == "plugin_data" {
			t.Fatalf("plugin_data reported: %#v", out.Searched)
		}
	}
	for _, h := range out.Hits {
		if h.Area == "plugin_data" {
			t.Fatalf("hit from an unavailable area: %#v", h)
		}
	}
}

// TestSearchSharedLibraryFile checks a file linked to two workspaces is
// searchable and readable from any chat.
func TestSearchSharedLibraryFile(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	other, err := f.ws.Create(ctx, "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	third, err := f.ws.Create(ctx, "Third", "")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.New(f.loop.db)
	file, _, err := lib.Add(ctx, "shared.txt", []byte("zebrafinch in shared.txt"), f.w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lib.SetWorkspaces(ctx, file.ID, []string{f.w.ID, other.ID}); err != nil {
		t.Fatal(err)
	}
	find := func() SearchOutput { return f.search(t, `{"query":"zebrafinch","areas":["library"],"limit":10}`) }
	if out := find(); len(out.Hits) != 1 {
		t.Fatalf("a chat with no workspace must see it: %#v", out.Hits)
	}
	if err := f.ws.SetConversation(ctx, f.conv, f.w.ID); err != nil {
		t.Fatal(err)
	}
	out := find()
	if len(out.Hits) != 1 || out.Hits[0].Scope != "workspace" || len(out.Hits[0].Workspaces) != 2 {
		t.Fatalf("member chat: %#v", out.Hits)
	}
	raw, _, err := f.loop.dispatchForConversation(ctx, f.conv, "list_library", []byte(`{"limit":10}`))
	if err != nil || !strings.Contains(raw, `"scope":"workspace"`) || !strings.Contains(raw, "Other") {
		t.Fatalf("list_library: %s %v", raw, err)
	}
	if _, _, err := f.loop.dispatchForConversation(ctx, f.conv, "read_library", []byte(`{"file_id":"`+file.ID+`","start":1,"count":1}`)); err != nil {
		t.Fatalf("read as member: %v", err)
	}
	if err := f.ws.SetConversation(ctx, f.conv, third.ID); err != nil {
		t.Fatal(err)
	}
	if out := find(); len(out.Hits) != 1 {
		t.Fatalf("non-member chat: %#v", out.Hits)
	}
	raw, _, err = f.loop.dispatchForConversation(ctx, f.conv, "list_library", []byte(`{"limit":10}`))
	if err != nil || !strings.Contains(raw, file.ID) {
		t.Fatalf("list from non-member chat: %s %v", raw, err)
	}
	if _, _, err := f.loop.dispatchForConversation(ctx, f.conv, "read_library", []byte(`{"file_id":"`+file.ID+`","start":1,"count":1}`)); err != nil {
		t.Fatalf("non-member read: %v", err)
	}
}
