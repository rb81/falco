// Tests the unified `search` tool and `read_chat`: default and named areas,
// workspace rules, the fixed merge order, paging, the searched and not_covered
// reports, and that the old per-source tools are gone.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"falco/internal/attachments"
	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/mailindex"
	"falco/internal/recordsearch"
	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/workspaces"
)

// fakeRecordSearch returns n fixed hits and records the workspace it was asked for.
type fakeRecordSearch struct {
	available bool
	asked     string
}

func (f *fakeRecordSearch) Available(context.Context) bool { return f.available }
func (f *fakeRecordSearch) Search(_ context.Context, workspace, query string, _, _ int, _ string) (recordsearch.Page, error) {
	f.asked = workspace + "|" + query
	return recordsearch.Page{Hits: []recordsearch.Hit{{Plugin: "P", Collection: "c", RecordID: "r1", Field: "f", Excerpt: "needle record"}}, Mode: "keyword", Untrusted: true, Notice: recordsearch.Notice}, nil
}

// SearchItems returns the same keyword-only fixture results.
func (f *fakeRecordSearch) SearchItems(ctx context.Context, workspace, query string, offset, limit int, mode string) (recordsearch.Page, error) {
	return f.Search(ctx, workspace, query, offset, limit, mode)
}

// fakeMailSearch returns one fixed message and says whether any mail is searchable.
type fakeMailSearch struct{ available bool }

func (f *fakeMailSearch) MailSearchAvailable(context.Context) bool { return f.available }
func (f *fakeMailSearch) SearchMail(context.Context, string, int, int, string) (mailindex.Page, error) {
	return mailindex.Page{Hits: []mailindex.Hit{{MessageID: 7, Subject: "Hello", From: "a@example.org", Excerpt: "needle mail"}}, Mode: "keyword", Untrusted: true}, nil
}

// SearchMailItems returns the same keyword-only fixture results.
func (f *fakeMailSearch) SearchMailItems(ctx context.Context, query string, offset, limit int, mode string) (mailindex.Page, error) {
	return f.SearchMail(ctx, query, offset, limit, mode)
}

// ListMessages returns a fixed two-message fixture.
func (f *fakeMailSearch) ListMessages(context.Context, int) (mailindex.MessageList, error) {
	return mailindex.MessageList{Messages: []mailindex.MessageSummary{
		{ID: 7, Account: "test", From: "a@example.org", Subject: "Hello", ReceivedAt: "2026-01-01T00:00:00Z", Role: "unknown"},
	}, Untrusted: true}, nil
}

// GetMessage returns a fixed message fixture.
func (f *fakeMailSearch) GetMessage(_ context.Context, id int64) (mailindex.MessageDetail, error) {
	if id != 7 {
		return mailindex.MessageDetail{}, errors.New("there is no received message with that id")
	}
	return mailindex.MessageDetail{ID: 7, Account: "test", From: "a@example.org", Subject: "Hello", Body: "needle mail", ReceivedAt: "2026-01-01T00:00:00Z", Role: "unknown", Untrusted: true}, nil
}

// indexedResultSearch exercises the indexed gateway path without a model.
type indexedResultSearch struct{ store *content.Store }

// MeaningChunkIDs reports that this keyword-only searcher has no vectors.
func (s indexedResultSearch) MeaningChunkIDs(context.Context, string, content.Scope, []string) ([]int64, string, error) {
	return nil, "", nil
}

// SearchMode applies the supplied scope before returning a keyword page.
func (s indexedResultSearch) SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, _ string) (embed.Page, error) {
	hits, err := s.store.Search(ctx, query, scope, kinds, offset, limit+1)
	if err != nil {
		return embed.Page{}, err
	}
	page := embed.Page{Mode: embed.ModeKeyword, More: len(hits) > limit}
	for _, h := range hits[:min(limit, len(hits))] {
		page.Hits = append(page.Hits, embed.Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text})
	}
	return page, nil
}

// searchFixture builds a loop with every area filled with one "needle" hit.
type searchFixture struct {
	loop *Loop
	conv string
	ws   *workspaces.Store
	w    workspaces.Workspace
}

func newSearchFixture(t *testing.T) *searchFixture {
	t.Helper()
	ctx := context.Background()
	loop, db, conv := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	f := &searchFixture{loop: loop, conv: conv, ws: workspaces.New(db)}
	var err error
	if f.w, err = f.ws.Create(ctx, "Work", ""); err != nil {
		t.Fatal(err)
	}
	lib := library.New(db)
	loop.library = lib
	for name, workspace := range map[string]string{"global.txt": "", "work.txt": f.w.ID} {
		if _, _, err := lib.Add(ctx, name, []byte("needle in "+name), workspace); err != nil {
			t.Fatal(err)
		}
		if _, err := lib.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, in := range []results.Input{{TaskID: "worker-1", Tool: "fetch", Text: "needle research"}, {TaskID: attachments.UploadPrefix + "a1", Tool: "pdf_text", Text: "needle attached"}} {
		if _, err := loop.gateway.results.Save(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	loop.mailSearch = &fakeMailSearch{available: true}
	loop.recordSearch = &fakeRecordSearch{available: true}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(conv), "needle chat"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, conv); err != nil {
		t.Fatal(err)
	}
	return f
}

// search runs the tool and decodes its answer.
func (f *searchFixture) search(t *testing.T, args string) SearchOutput {
	t.Helper()
	raw, mutating, err := f.loop.dispatchForConversation(context.Background(), f.conv, "search", []byte(args))
	if err != nil || mutating {
		t.Fatalf("search %s: %v (mutating %v)", args, err, mutating)
	}
	var out SearchOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// areasOf lists the areas of the hits, in order.
func areasOf(out SearchOutput) string {
	var names []string
	for _, h := range out.Hits {
		names = append(names, h.Area)
	}
	return strings.Join(names, ",")
}

// TestSearchAllAreasByDefault checks the default covers every area, merged in
// the fixed round-robin order, with every hit marked untrusted.
func TestSearchAllAreasByDefault(t *testing.T) {
	f := newSearchFixture(t)
	out := f.search(t, `{"query":"needle","limit":20}`)
	if got := areasOf(out); got != "library,attachments,research,email,plugin_data,all_chats,library" {
		t.Fatalf("areas: %s", got)
	}
	var searched []string
	for _, s := range out.Searched {
		searched = append(searched, s.Area)
	}
	if strings.Join(searched, ",") != "library,attachments,research,email,plugin_data,all_chats" {
		t.Fatalf("searched: %v", searched)
	}
	if !out.Untrusted || out.Notice == "" || out.More {
		t.Fatalf("page: %#v", out)
	}
	for _, h := range out.Hits {
		if !h.Untrusted || h.ID == "" || h.Excerpt == "" {
			t.Fatalf("hit: %#v", h)
		}
	}
	if out.Hits[3].ID != "7" || out.Hits[5].ChatID != f.conv {
		t.Fatalf("ids: %#v", out.Hits)
	}
}

// TestSearchRetrievalMatrixAcrossWorkspaceContexts checks every search area
// from chats with no workspace, a matching workspace and another workspace.
func TestSearchRetrievalMatrixAcrossWorkspaceContexts(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	other, err := f.ws.Create(ctx, "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	workspaces := []struct {
		name string
		id   string
	}{
		{"no workspace", ""},
		{"matching workspace", f.w.ID},
		{"other workspace", other.ID},
	}
	want := map[string]int{
		"library": 2, "attachments": 1, "research": 1, "email": 1,
		"plugin_data": 1, "all_chats": 1,
	}
	for _, current := range workspaces {
		if err := f.ws.SetConversation(ctx, f.conv, current.id); err != nil {
			t.Fatal(err)
		}
		out := f.search(t, `{"query":"needle","limit":20}`)
		got := make(map[string]int)
		for _, hit := range out.Hits {
			got[hit.Area]++
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s retrieval matrix: got %v, want %v", current.name, got, want)
		}
		out = f.search(t, `{"query":"needle","areas":["this_chat"],"limit":5}`)
		if len(out.Hits) != 1 || out.Hits[0].ChatID != f.conv {
			t.Errorf("%s this_chat: %#v", current.name, out.Hits)
		}
	}
}

// TestSearchNamedAreas checks each area on its own, and that the upload split
// of the result store is by origin.
func TestSearchNamedAreas(t *testing.T) {
	f := newSearchFixture(t)
	for area, want := range map[string]string{
		"attachments": "needle attached", "research": "needle research",
		"email": "needle mail", "plugin_data": "needle record", "this_chat": "needle chat", "all_chats": "needle chat",
	} {
		out := f.search(t, fmt.Sprintf(`{"query":"needle","areas":[%q],"limit":5}`, area))
		if len(out.Hits) != 1 || out.Hits[0].Excerpt != want || len(out.Searched) != 1 || out.Searched[0].Area != area {
			t.Errorf("%s: %#v", area, out)
		}

	}
	library := f.search(t, `{"query":"needle","areas":["library"],"limit":5}`)
	if len(library.Hits) != 2 || len(library.Searched) != 1 || library.Searched[0].Area != "library" {
		t.Fatalf("library: %#v", library)
	}
	out := f.search(t, `{"query":"needle","areas":["research","email"],"limit":5}`)
	if areasOf(out) != "research,email" {
		t.Fatalf("two areas: %s", areasOf(out))
	}
	// Naming both chat areas runs one search and reports both.
	out = f.search(t, `{"query":"needle","areas":["this_chat","all_chats"],"limit":5}`)
	if len(out.Hits) != 1 || len(out.Searched) != 2 {
		t.Fatalf("both chat areas: %#v", out)
	}
}

// TestResultOriginsBeforePaging finds a minority origin after 200 other hits.
func TestResultOriginsBeforePaging(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	for _, pair := range []struct{ word, common, rare string }{
		{"earlierresearch", "worker-", attachments.UploadPrefix},
		{"earlieruploads", attachments.UploadPrefix, "worker-"},
	} {
		for i := 0; i < 205; i++ {
			_, err := f.loop.gateway.results.Save(ctx, results.Input{TaskID: fmt.Sprintf("%s%d", pair.common, i), Tool: "fetch", Text: pair.word})
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.loop.gateway.results.Save(ctx, results.Input{TaskID: pair.rare + "rare", Tool: "fetch", Text: pair.word}); err != nil {
			t.Fatal(err)
		}
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			f.loop.gateway.search = indexedResultSearch{content.New(f.loop.db)}
		}
		for _, tc := range []struct{ word, area string }{{"earlierresearch", areaAttachments}, {"earlieruploads", areaResearch}} {
			out := f.search(t, fmt.Sprintf(`{"query":%q,"areas":[%q],"mode":"keyword","limit":5}`, tc.word, tc.area))
			if len(out.Hits) != 1 || out.More || out.Hits[0].Area != tc.area {
				t.Fatalf("indexed=%v %s: %+v", indexed, tc.area, out)
			}
		}
	}
}

// TestSearchWorkspaceRules checks all Library files are reachable from any chat.
func TestSearchWorkspaceRules(t *testing.T) {
	f := newSearchFixture(t)
	out := f.search(t, `{"query":"needle","areas":["library"],"limit":5}`)
	if len(out.Hits) != 2 {
		t.Fatalf("outside a workspace: %#v", out.Hits)
	}
	if err := f.ws.SetConversation(context.Background(), f.conv, f.w.ID); err != nil {
		t.Fatal(err)
	}
	out = f.search(t, `{"query":"needle","areas":["library","plugin_data"],"limit":5}`)
	if len(out.Hits) != 3 || f.loop.recordSearch.(*fakeRecordSearch).asked != "|needle" {
		t.Fatalf("in the workspace: %#v", out.Hits)
	}
}

// TestSearchChatsAcrossWorkspaces checks all_chats reaches every workspace,
// while this_chat reaches only the current chat.
func TestSearchChatsAcrossWorkspaces(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	db := f.loop.db
	add := func(workspace string) string {
		id, err := inbox.CreateConversation(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if workspace != "" {
			if err := f.ws.SetConversation(ctx, id, workspace); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "needle elsewhere"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.loop.importInbox(ctx, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sameScope := add("")
	otherScope := add(f.w.ID)
	out := f.search(t, `{"query":"needle","areas":["all_chats"],"limit":10}`)
	got := map[string]bool{}
	for _, h := range out.Hits {
		got[h.ChatID] = true
	}
	if len(out.Hits) != 3 || !got[f.conv] || !got[sameScope] || !got[otherScope] {
		t.Fatalf("all_chats: %#v", out.Hits)
	}
	// Newest first.
	if out.Hits[0].ChatID != otherScope {
		t.Fatalf("order: %#v", out.Hits)
	}
	out = f.search(t, `{"query":"needle","areas":["this_chat"],"limit":10}`)
	if len(out.Hits) != 1 || out.Hits[0].ChatID != f.conv || out.Hits[0].Area != "this_chat" {
		t.Fatalf("this_chat: %#v", out.Hits)
	}
}

// TestSearchSilentlyOmitsUnavailableAreas checks an area the agent may not see
// is neither searched nor reported, even when named.
func TestSearchSilentlyOmitsUnavailableAreas(t *testing.T) {
	f := newSearchFixture(t)
	f.loop.mailSearch = &fakeMailSearch{available: false}
	f.loop.recordSearch = &fakeRecordSearch{available: false}
	f.loop.library = nil
	for _, args := range []string{`{"query":"needle","limit":20}`, `{"query":"needle","areas":["email","plugin_data","library"],"limit":20}`} {
		out := f.search(t, args)
		for _, s := range out.Searched {
			if s.Area == "email" || s.Area == "plugin_data" || s.Area == "library" {
				t.Fatalf("%s: unavailable area searched: %#v", args, out.Searched)
			}
		}
		for _, h := range out.Hits {
			if h.Area == "email" || h.Area == "plugin_data" || h.Area == "library" {
				t.Fatalf("%s: hit from an unavailable area: %#v", args, h)
			}
		}
	}
	// Naming only unavailable areas gives an empty, well-formed answer.
	out := f.search(t, `{"query":"needle","areas":["email"],"limit":5}`)
	if len(out.Hits) != 0 || len(out.Searched) != 0 {
		t.Fatalf("only unavailable: %#v", out)
	}
}

// TestSearchPagingIsStable checks pages are slices of one deterministic order.
func TestSearchPagingIsStable(t *testing.T) {
	f := newSearchFixture(t)
	full := f.search(t, `{"query":"needle","limit":20}`)
	first := f.search(t, `{"query":"needle","limit":4}`)
	if !first.More || first.NextOffset != 4 {
		t.Fatalf("first page: %#v", first)
	}
	second := f.search(t, `{"query":"needle","offset":4,"limit":4}`)
	if second.More || len(second.Hits) != 3 {
		t.Fatalf("second page: %#v", second)
	}
	joined := append(first.Hits, second.Hits...)
	for i := range full.Hits {
		if !reflect.DeepEqual(joined[i], full.Hits[i]) {
			t.Fatalf("hit %d differs: %#v vs %#v", i, joined[i], full.Hits[i])
		}
	}
	again := f.search(t, `{"query":"needle","limit":20}`)
	if areasOf(again) != areasOf(full) {
		t.Fatal("merge order changed between identical searches")
	}
}

// TestSearchWindowContinuation reports when matches extend beyond the tool window.
func TestSearchWindowContinuation(t *testing.T) {
	f := newSearchFixture(t)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		if _, err := f.loop.gateway.results.Save(ctx, results.Input{TaskID: fmt.Sprintf("worker-%d", i), Text: "uniquewindow"}); err != nil {
			t.Fatal(err)
		}
	}
	last := f.search(t, `{"query":"uniquewindow","areas":["research"],"limit":20,"offset":80}`)
	if len(last.Hits) != 20 || last.More || last.WindowExhausted {
		t.Fatalf("exactly 100 matches: %+v", last)
	}
	if _, err := f.loop.gateway.results.Save(ctx, results.Input{TaskID: "worker-last", Text: "uniquewindow"}); err != nil {
		t.Fatal(err)
	}
	page := f.search(t, `{"query":"uniquewindow","areas":["research"],"limit":20,"offset":60}`)
	if !page.More || page.NextOffset != 80 || page.WindowExhausted {
		t.Fatalf("before boundary: %+v", page)
	}
	page = f.search(t, `{"query":"uniquewindow","areas":["research"],"limit":20,"offset":80}`)
	if len(page.Hits) != 20 || page.More || page.NextOffset != 0 || !page.WindowExhausted {
		t.Fatalf("at boundary: %+v", page)
	}
}

// TestSearchInterleavesByRank checks two hits of one area come after the first
// hit of every other area.
func TestSearchInterleavesByRank(t *testing.T) {
	f := newSearchFixture(t)
	if _, err := f.loop.gateway.results.Save(context.Background(), results.Input{TaskID: "worker-2", Tool: "fetch", Text: "needle research again"}); err != nil {
		t.Fatal(err)
	}
	out := f.search(t, `{"query":"needle","limit":20}`)
	if got := areasOf(out); got != "library,attachments,research,email,plugin_data,all_chats,library,research" {
		t.Fatalf("order: %s", got)
	}
}

// TestSearchReportsWhatWasNotCovered checks keyword-only areas are reported
// when meaning was asked for, and not when keywords were asked for.
func TestSearchReportsWhatWasNotCovered(t *testing.T) {
	f := newSearchFixture(t)
	out := f.search(t, `{"query":"needle","limit":5}`)
	if len(out.NotCovered) != 1 || !strings.Contains(out.NotCovered[0], "library") || !strings.Contains(out.NotCovered[0], "research") ||
		!strings.Contains(out.NotCovered[0], "all_chats") {
		t.Fatalf("not_covered: %v", out.NotCovered)
	}
	if out := f.search(t, `{"query":"needle","mode":"keyword","limit":5}`); len(out.NotCovered) != 0 {
		t.Fatalf("keyword: %v", out.NotCovered)
	}
}

// TestSearchRejectsBadArguments checks areas, mode and page limits.
func TestSearchRejectsBadArguments(t *testing.T) {
	f := newSearchFixture(t)
	for _, bad := range []string{
		`{"query":"x","limit":0}`, `{"query":"x","limit":21}`, `{"query":"x","limit":5,"offset":-1}`,
		`{"query":"x","limit":20,"offset":81}`, `{"query":" ","limit":1}`, `{"query":"x","limit":1,"mode":"fuzzy"}`,
		`{"query":"x","limit":1,"areas":["results"]}`, `{"query":"x","limit":1,"sources":["library"]}`,
	} {
		if _, _, err := f.loop.dispatchForConversation(context.Background(), f.conv, "search", []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// TestOldSearchToolsAreGone checks the model sees one search tool and the old
// per-source names are neither listed nor callable.
func TestOldSearchToolsAreGone(t *testing.T) {
	f := newSearchFixture(t)
	tools, err := f.loop.tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range tools {
		have[tool.Name] = true
	}
	for _, name := range []string{"search", "read_chat", "read_result", "read_library", "list_library"} {
		if !have[name] {
			t.Errorf("tool %s missing", name)
		}
	}
	for _, name := range []string{"search_results", "search_library", "search_messages", "search_records", "search_conversation"} {
		if have[name] || findTool(name) != nil || f.loop.toolAllowed(name) {
			t.Errorf("old tool %s still offered", name)
		}
		if _, _, err := f.loop.dispatch(context.Background(), name, []byte(`{"query":"x","limit":1}`)); err == nil {
			t.Errorf("old tool %s ran", name)
		}
	}
}

// TestReadChat checks reading around a hit, bounds, and cross-workspace reads.
func TestReadChat(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	for _, text := range []string{"second turn", "third turn"} {
		if _, err := inbox.Send(ctx, f.loop.db, inbox.Conversation(f.conv), text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.loop.importInbox(ctx, f.conv); err != nil {
		t.Fatal(err)
	}
	hit := f.search(t, `{"query":"needle","areas":["this_chat"],"limit":1}`).Hits[0]
	read := func(chat, id string, before, after int) (ChatPage, error) {
		raw, _, err := f.loop.dispatchForConversation(ctx, f.conv, "read_chat", []byte(fmt.Sprintf(`{"chat_id":%q,"turn_id":%s,"before":%d,"after":%d}`, chat, id, before, after)))
		var page ChatPage
		if err == nil {
			err = json.Unmarshal([]byte(raw), &page)
		}
		return page, err
	}
	page, err := read(hit.ChatID, hit.ID, 0, 2)
	if err != nil || len(page.Turns) != 3 || page.Turns[0].Text != "needle chat" || page.Turns[2].Text != "third turn" || !page.Untrusted {
		t.Fatalf("read: %#v %v", page, err)
	}
	if _, err := read(hit.ChatID, hit.ID, 5, 0); err == nil {
		t.Error("accepted too many turns")
	}
	// A chat in another workspace can also be read.
	other, err := inbox.CreateConversation(ctx, f.loop.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ws.SetConversation(ctx, other, f.w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, f.loop.db, inbox.Conversation(other), "secret needle"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.loop.importInbox(ctx, other); err != nil {
		t.Fatal(err)
	}
	var turn int64
	if err := f.loop.db.QueryRowContext(ctx, `SELECT min(id) FROM conversation_turns WHERE conversation_id = ?`, other).Scan(&turn); err != nil {
		t.Fatal(err)
	}
	if page, err := read(other, fmt.Sprint(turn), 0, 0); err != nil || len(page.Turns) != 1 || page.Turns[0].Text != "secret needle" {
		t.Fatalf("read a chat of another workspace: %#v, %v", page, err)
	}
	// A turn id of this chat paired with another chat id does not leak either.
	if _, err := read(other, hit.ID, 0, 0); err == nil {
		t.Error("read a turn under the wrong chat")
	}
}

// TestContextPrunesSearchOutput checks old answers retain short excerpts and
// stored history is untouched when reloadable excerpts are shortened.
func TestContextPrunesSearchOutput(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	loop, db, id := f.loop, f.loop.db, f.conv
	// A long chat turn gives pruning something worth replacing.
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "needle "+strings.Repeat("padding ", 120)); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	args := `{"query":"needle","limit":10}`
	call, err := loop.saveResponse(ctx, id, owner, "call", "search", args, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := loop.dispatchForConversation(ctx, id, "search", []byte(args))
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.saveResult(ctx, id, owner, call, "search", raw, false); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.saveResponse(ctx, id, owner, "assistant", "", "old answer", nil); err != nil {
		t.Fatal(err)
	}
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "a later question"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = historyBytes(history) - 200
	config.PruneTriggerPercent, config.PruneTargetPercent = 100, 50
	pruned, err := NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := pruned.contextMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var out SearchOutput
	for _, m := range messages {
		if m.Kind == "tool" && m.Name == "search" {
			if err := json.Unmarshal([]byte(m.Content), &out); err != nil {
				t.Fatal(err)
			}
		}
	}
	seen := map[string]bool{}
	for _, h := range out.Hits {
		seen[h.Area] = true
		switch h.Area {
		case "email", "plugin_data":
			if !strings.Contains(h.Excerpt, "needle") || h.ExcerptTruncated {
				t.Fatalf("%s excerpt must stay: %#v", h.Area, h)
			}
		default:
			if !strings.Contains(h.Excerpt, "needle") || len(h.Excerpt) > 240 || h.ID == "" {
				t.Fatalf("%s excerpt not retained: %#v", h.Area, h)
			}
			if h.Area == areaAllChats && strings.HasPrefix(h.Excerpt, "needle padding") && !h.ExcerptTruncated {
				t.Fatalf("long chat excerpt not marked truncated: %#v", h)
			}
		}
	}
	if len(seen) < 6 {
		t.Fatalf("hits lost: %#v", out)
	}
	after, err := loop.History(ctx, id, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range after {
		if m.Kind == "tool" && m.Name == "search" && m.Content != raw {
			t.Fatal("stored search answer was changed")
		}
	}
}

// TestSearchPlaceholderKeepsExcerpt checks pruning retains a bounded UTF-8 excerpt.
func TestSearchPlaceholderKeepsExcerpt(t *testing.T) {
	original := SearchOutput{Hits: []SearchAreaHit{
		{Area: areaLibrary, ID: "file", Number: 1, Excerpt: strings.Repeat("é", 200)},
		{Area: areaAllChats, ID: "1", ChatID: "chat", Excerpt: "short excerpt"},
	}}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	placeholder, ok := resultPlaceholder("search", `{"query":"topic","mode":"meaning","limit":2}`, string(raw))
	if !ok {
		t.Fatal("search result was not recognized")
	}
	var result SearchOutput
	if err := json.Unmarshal([]byte(placeholder), &result); err != nil {
		t.Fatal(err)
	}
	if result.Hits[0].Excerpt != strings.Repeat("é", 120) || !result.Hits[0].ExcerptTruncated {
		t.Fatalf("long excerpt: %+v", result.Hits[0])
	}
	if result.Hits[1].Excerpt != "short excerpt" || result.Hits[1].ExcerptTruncated {
		t.Fatalf("short excerpt: %+v", result.Hits[1])
	}
}

// TestSearchHitStillStoredAcceptsScoredPassages verifies a middle-of-chunk
// excerpt remains eligible for pruning only while that passage is present.
func TestSearchHitStillStoredAcceptsScoredPassages(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	result, err := f.loop.gateway.results.Save(ctx, results.Input{TaskID: "passage-worker", Tool: "test", Text: "prefix scored passage suffix"})
	if err != nil {
		t.Fatal(err)
	}
	hit := SearchAreaHit{Area: areaResearch, ID: result.ID, Number: 1, Excerpt: "scored passage"}
	ok, err := searchHitStillStored(ctx, f.loop.db, hit)
	if err != nil || !ok {
		t.Fatalf("stored middle passage: %v %v", ok, err)
	}
	hit.Excerpt = "absent passage"
	ok, err = searchHitStillStored(ctx, f.loop.db, hit)
	if err != nil || ok {
		t.Fatalf("changed passage: %v %v", ok, err)
	}
}

// statusSearcher is a result search that finds nothing and reports a fixed
// embedding status; plainSearcher is the same without a status.
type statusSearcher struct {
	plainSearcher
	status embed.MeaningStatus
}

func (s statusSearcher) MeaningStatus(context.Context) embed.MeaningStatus { return s.status }

type plainSearcher struct{}

// MeaningChunkIDs reports that this searcher has no vectors.
func (plainSearcher) MeaningChunkIDs(context.Context, string, content.Scope, []string) ([]int64, string, error) {
	return nil, "", nil
}

func (plainSearcher) SearchMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	return embed.Page{Mode: embed.ModeKeyword}, nil
}

// TestSearchReportsMeaningStatus checks the embedding status is surfaced as
// meaning_search and drives the not_covered note: off, building with the
// pending count, ready, and absent when the search layer cannot tell.
func TestSearchReportsMeaningStatus(t *testing.T) {
	f := newSearchFixture(t)
	args := `{"query":"needle","areas":["research"],"limit":5}`
	for _, c := range []struct {
		status embed.MeaningStatus
		note   string
	}{
		{embed.MeaningStatus{State: embed.MeaningOff}, "Meaning search is off"},
		{embed.MeaningStatus{State: embed.MeaningBuilding, Pending: 42}, "still being built (42 chunks waiting)"},
		{embed.MeaningStatus{State: embed.MeaningReady}, "ready but was not used"},
	} {
		f.loop.gateway.search = statusSearcher{status: c.status}
		out := f.search(t, args)
		if out.MeaningSearch == nil || *out.MeaningSearch != c.status {
			t.Fatalf("%s: meaning_search %#v", c.status.State, out.MeaningSearch)
		}
		if len(out.NotCovered) < 1 || !strings.Contains(out.NotCovered[0], c.note) || !strings.Contains(out.NotCovered[0], "research") {
			t.Fatalf("%s: not_covered %v", c.status.State, out.NotCovered)
		}
	}
	f.loop.gateway.search = plainSearcher{}
	out := f.search(t, args)
	if out.MeaningSearch != nil || len(out.NotCovered) != 1 || !strings.Contains(out.NotCovered[0], "was not used,") {
		t.Fatalf("no status: %#v %v", out.MeaningSearch, out.NotCovered)
	}
	f.loop.gateway.search = statusSearcher{status: embed.MeaningStatus{State: embed.MeaningReady}}
	raw, _ := json.Marshal(f.search(t, `{"query":"needle","areas":["this_chat"],"limit":5}`))
	if !strings.Contains(string(raw), `"meaning_search"`) {
		t.Fatalf("status missing from the answer: %s", raw)
	}
}

// helpSearchFixture seeds the bundled help files into a skills store on the
// fixture database and attaches the store to the loop.
func helpSearchFixture(t *testing.T) *searchFixture {
	t.Helper()
	f := newSearchFixture(t)
	store := skills.New(f.loop.db)
	if err := help.Seed(context.Background(), store, content.New(f.loop.db)); err != nil {
		t.Fatal(err)
	}
	f.loop.skills = store
	return f
}

// TestSearchHelpArea checks the help area keyword-searches the bundled help
// files: every query word in one line, ranked by matching lines then ID,
// plugin skills never exposed, and hits readable with read_help.
func TestSearchHelpArea(t *testing.T) {
	ctx := context.Background()
	f := helpSearchFixture(t)
	if err := f.loop.skills.SeedBundle(ctx, []skills.CoreSkill{
		{ID: "weather-plugin", Version: "1", Text: "pdf charts and pptx slides about weather"},
	}); err != nil {
		t.Fatal(err)
	}
	out := f.search(t, `{"query":"pdf","areas":["help"],"limit":10}`)
	if len(out.Searched) != 1 || out.Searched[0].Area != areaHelp || out.Searched[0].Mode != embed.ModeKeyword {
		t.Fatalf("searched: %#v", out.Searched)
	}
	if len(out.Hits) == 0 {
		t.Fatal("no help hits for pdf")
	}
	for _, h := range out.Hits {
		if h.Area != areaHelp || !strings.HasPrefix(h.ID, "help/") || h.Excerpt == "" || h.Title == "" || !h.Untrusted {
			t.Fatalf("hit: %#v", h)
		}
		if h.ID == "weather-plugin" {
			t.Fatalf("plugin skill leaked into the help area: %#v", h)
		}
	}
	// Every query word must appear somewhere in the same file.
	if out := f.search(t, `{"query":"pdf zzz-no-such-word","areas":["help"],"limit":10}`); len(out.Hits) != 0 {
		t.Fatalf("all-words rule broken: %#v", out.Hits)
	}
	// Files rank by matching-line count, then ID. Recompute the expected
	// order from the seeded store so the check does not depend on the exact
	// wording of the bundled files.
	out = f.search(t, `{"query":"overflow refused","areas":["help"],"limit":10}`)
	if len(out.Hits) == 0 {
		t.Fatal("no help hits for overflow refused")
	}
	got := make([]string, len(out.Hits))
	for i, h := range out.Hits {
		got[i] = h.ID
	}
	if want := rankedHelpIDs(t, f.loop.skills, []string{"overflow", "refused"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking: got %v, want %v", got, want)
	}
	// A hit reads back with read_help.
	var hit SearchAreaHit
	for _, h := range out.Hits {
		if h.ID == "help/style-pptx" {
			hit = h
		}
	}
	if hit.ID == "" || !strings.Contains(strings.ToLower(hit.Excerpt), "overflow") {
		t.Fatalf("style-pptx hit: %#v", hit)
	}
	raw, mutating, err := f.loop.dispatchForConversation(ctx, f.conv, "read_help", []byte(fmt.Sprintf(`{"id":%q}`, hit.ID)))
	if err != nil || mutating {
		t.Fatalf("read_help: %v (mutating %v)", err, mutating)
	}
	var page HelpPage
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatal(err)
	}
	if page.ID != "help/style-pptx" || page.TotalLines == 0 || len(page.Lines) == 0 || page.Lines[0].Line != 1 || !page.Untrusted {
		t.Fatalf("help page: %#v", page)
	}
}

// rankedHelpIDs computes the expected keyword order of the help area for the
// given query words: files under "help/" that contain every word, ranked by
// the number of lines containing any word, then by ID.
func rankedHelpIDs(t *testing.T, s *skills.Store, words []string) []string {
	t.Helper()
	list, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	type match struct {
		id    string
		lines int
	}
	var matches []match
	for _, skill := range list {
		if !strings.HasPrefix(skill.Core.ID, "help/") {
			continue
		}
		text := strings.ToLower(skill.Core.Text)
		all := true
		for _, word := range words {
			if !strings.Contains(text, word) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		lines := 0
		for _, line := range strings.Split(skill.Core.Text, "\n") {
			lower := strings.ToLower(line)
			for _, word := range words {
				if strings.Contains(lower, word) {
					lines++
					break
				}
			}
		}
		matches = append(matches, match{skill.Core.ID, lines})
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].lines != matches[j].lines {
			return matches[i].lines > matches[j].lines
		}
		return matches[i].id < matches[j].id
	})
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.id
	}
	return out
}

// TestSearchHelpAreaInDefaultMerge checks the help area joins the default
// search between plugin_data and the chats when a skills store is configured.
func TestSearchHelpAreaInDefaultMerge(t *testing.T) {
	f := helpSearchFixture(t)
	out := f.search(t, `{"query":"needle","limit":20}`)
	var searched []string
	for _, s := range out.Searched {
		searched = append(searched, s.Area)
	}
	if want := "library,attachments,research,email,plugin_data,help,all_chats"; strings.Join(searched, ",") != want {
		t.Fatalf("searched: %v, want %s", searched, want)
	}
}

// TestSearchHelpAreaAbsentWithoutStore checks the help area is silently not
// covered when no skills store is configured, even when named.
func TestSearchHelpAreaAbsentWithoutStore(t *testing.T) {
	f := newSearchFixture(t)
	out := f.search(t, `{"query":"pdf","areas":["help"],"limit":5}`)
	if len(out.Hits) != 0 || len(out.Searched) != 0 {
		t.Fatalf("help without a store: %#v", out)
	}
	out = f.search(t, `{"query":"needle","limit":20}`)
	for _, s := range out.Searched {
		if s.Area == areaHelp {
			t.Fatalf("help searched without a store: %#v", out.Searched)
		}
	}
}

// TestSearchHelpAreaPaginated checks that a paged search (offset >= 1) still
// succeeds: the help area is in every default search, and its per-call limit
// is clamped to the shared help.MaxSearchHits instead of failing the whole
// search with "help limit is 1 to 20". The offset is applied to the merged list
// afterwards, so pages stay slices of one deterministic order.
func TestSearchHelpAreaPaginated(t *testing.T) {
	f := helpSearchFixture(t)
	// Default areas include help, so the second page of a default search
	// must not fail.
	out := f.search(t, `{"query":"pdf","limit":20,"offset":1}`)
	if len(out.Hits) == 0 {
		t.Fatalf("no hits on page 2 of a default search: %#v", out)
	}
	searchedHelp := false
	for _, s := range out.Searched {
		if s.Area == areaHelp {
			searchedHelp = true
		}
	}
	if !searchedHelp {
		t.Fatalf("help not searched on a paginated default search: %#v", out.Searched)
	}
	// Help only, paginated.
	out = f.search(t, `{"query":"pdf","areas":["help"],"limit":20,"offset":1}`)
	if len(out.Searched) != 1 || out.Searched[0].Area != areaHelp || len(out.Hits) == 0 {
		t.Fatalf("help-only page 2: %#v", out)
	}
	for _, h := range out.Hits {
		if h.Area != areaHelp || !strings.HasPrefix(h.ID, "help/") {
			t.Fatalf("bad help hit: %#v", h)
		}
	}
	// The deepest allowed window (offset 80 + limit 20) also works.
	out = f.search(t, `{"query":"style","limit":20,"offset":80}`)
	searchedHelp = false
	for _, s := range out.Searched {
		if s.Area == areaHelp {
			searchedHelp = true
		}
	}
	if !searchedHelp {
		t.Fatalf("deep window did not search help: %#v", out.Searched)
	}
	// Paging stays consistent: page 2 of the help area continues page 1.
	first := f.search(t, `{"query":"the","areas":["help"],"limit":2,"offset":0}`)
	second := f.search(t, `{"query":"the","areas":["help"],"limit":2,"offset":2}`)
	full := f.search(t, `{"query":"the","areas":["help"],"limit":20,"offset":0}`)
	joined := append(append([]SearchAreaHit(nil), first.Hits...), second.Hits...)
	if len(joined) > len(full.Hits) {
		t.Fatalf("pages exceed the full list: %d > %d", len(joined), len(full.Hits))
	}
	for i := range joined {
		if joined[i].ID != full.Hits[i].ID {
			t.Fatalf("hit %d differs across pages: %s vs %s", i, joined[i].ID, full.Hits[i].ID)
		}
	}
}
