// Tests for mail search through the adapter: that only accepted mail is
// searchable, that release and rejection take effect at once, that an account
// the agent may not read never shows, and that quarantined text never appears
// in any search path.
package channel

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/mailindex"
	"falco/internal/plugins"
)

// keywordSearch is a MailSearcher over the content store's keyword search.
type keywordSearch struct{ s *content.Store }

// SearchMode runs a plain keyword search, so tests need no embedding engine.
func (k keywordSearch) SearchMode(ctx context.Context, q string, scope content.Scope, kinds []string, offset, limit int, _ string) (embed.Page, error) {
	hits, err := k.s.Search(ctx, q, scope, kinds, offset, limit)
	if err != nil {
		return embed.Page{}, err
	}

	var p embed.Page
	p.Mode = "keyword"
	for _, h := range hits {
		p.Hits = append(p.Hits, embed.Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text, Via: "keyword"})
	}
	return p, nil
}

// passageMailSearch provides a short scored passage for an accepted message.
type passageMailSearch struct{ keywordSearch }

// SearchItemsMode preserves scoped results and adds their scored passage.
func (s passageMailSearch) SearchItemsMode(ctx context.Context, q string, scope content.Scope, kinds []string, offset, limit int, mode string) (embed.Page, error) {
	page, err := s.SearchMode(ctx, q, scope, kinds, offset, limit, mode)
	page.Mode = embed.ModeMeaning
	for i := range page.Hits {
		page.Hits[i].Passage = "pangolin visit"
		page.Hits[i].PassageTruncated = true
	}
	return page, err
}

// TestMailSearchItemsUsesScoredPassage keeps the truncation marker for a short
// scored piece while still applying the adapter's mail access checks.
func TestMailSearchItemsUsesScoredPassage(t *testing.T) {
	f := mailFixture(t)
	f.client.opts.Search = passageMailSearch{keywordSearch{content.New(f.client.store.db)}}
	page, err := f.client.SearchMailItems(context.Background(), "pangolin", 0, 10, embed.ModeMeaning)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Excerpt != "pangolin visit" || !page.Hits[0].ExcerptTruncated {
		t.Fatalf("meaning passage: %+v %v", page, err)
	}
}

// TestMailSearchIncludesAllEligibleAccounts keeps every approved account in scope.
func TestMailSearchIncludesAllEligibleAccounts(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	want := make(map[int64]bool)
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("account%03d", i)
		if _, err := f.store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: id, PluginID: "testmail", PluginVersion: "1.0.0",
			Name: id, Enabled: true, Deletable: true, Access: "read", ApprovePermissions: true}); err != nil {
			t.Fatal(err)
		}
		if err := f.client.Sync(ctx, id); err != nil {
			t.Fatal(err)
		}
		messageID, err := f.client.store.CreateMessage(ctx, Message{
			PluginID: "testmail", InstanceID: id, Direction: "in", Status: MsgReceived,
			Subject: id, Body: "allaccountpangolin", IdempotencyKey: NewKey(),
			Recipients: []Recipient{{Identifier: "eve@example.com", IdentifierType: "email", Role: "from"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if i < 69 {
			want[messageID] = true
		}
	}
	if err := f.store.SetEnabled(ctx, "account069", false); err != nil {
		t.Fatal(err)
	}
	page, err := f.client.SearchMail(ctx, "allaccountpangolin", 0, 100, "keyword")
	if err != nil || len(page.Hits) != len(want) {
		t.Fatalf("search: %+v, %v", page, err)
	}
	for _, hit := range page.Hits {
		if !want[hit.MessageID] || hit.InstanceID == "account069" {
			t.Fatalf("unexpected or repeated message: %+v", hit)
		}
		delete(want, hit.MessageID)
	}
}

// mailFixture polls three messages: one accepted, one the guardian
// quarantines and one from an unapproved sender.
func mailFixture(t *testing.T) *inboxFixture {
	t.Helper()
	f := newInboxFixture(t, `{"cursor":"c","more":false,"messages":[`+
		msg("1", "eve@example.com", "pangolin visit")+`,`+
		msg("2", "eve@example.com", "verdict:malicious narwhal")+`,`+
		msg("3", "stranger@example.com", "axolotl")+`]}`)
	f.client.opts.Search = keywordSearch{content.New(f.client.store.db)}
	f.approve(t, "eve@example.com")
	if _, err := f.client.Poll(context.Background(), "mail"); err != nil {
		t.Fatal(err)
	}
	return f
}

// search runs SearchMail and returns the hit message ids.
func search(t *testing.T, f *inboxFixture, q string) []int64 {
	t.Helper()
	page, err := f.client.SearchMail(context.Background(), q, 0, 10, "keyword")
	if err != nil {
		t.Fatal(err)
	}
	if !page.Untrusted || page.Notice == "" {
		t.Fatal("a page must be marked untrusted")
	}
	var ids []int64
	for _, h := range page.Hits {
		ids = append(ids, h.MessageID)
	}
	return ids
}

// TestMailSearchLifecycle checks accepted, quarantined, released and rejected mail.
func TestMailSearchLifecycle(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if ids := search(t, f, "pangolin"); len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("accepted mail: %v", ids)
	}
	for _, q := range []string{"narwhal", "axolotl", "malicious"} {
		if ids := search(t, f, q); len(ids) != 0 {
			t.Fatalf("quarantined text %q found: %v", q, ids)
		}
	}
	// The raw index has no quarantined text either, so no other path can leak it.
	for _, q := range []string{"narwhal", "axolotl"} {
		if hits, _ := content.New(f.client.store.db).Search(ctx, q, content.Scope{Everywhere: true}, nil, 0, 10); len(hits) != 0 {
			t.Fatalf("quarantined text %q is in the content store", q)
		}
	}
	if err := f.client.Release(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "axolotl"); len(ids) != 1 {
		t.Fatalf("released mail not searchable: %v", ids)
	}
	if err := f.client.Discard(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "narwhal"); len(ids) != 0 {
		t.Fatalf("rejected mail searchable: %v", ids)
	}
}

// TestMailSearchRecheckErrors distinguishes an inaccessible message from a failed lookup.
func TestMailSearchRecheckErrors(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	db := f.client.store.db
	if _, err := db.ExecContext(ctx, `UPDATE channel_messages SET status = 'quarantined' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	page, err := f.client.SearchMail(ctx, "pangolin", 0, 10, "keyword")
	if err != nil || len(page.Hits) != 0 {
		t.Fatalf("inaccessible stale hit: %+v, %v", page, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE channel_messages SET status = 'received', recipients_json = 'invalid' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.SearchMail(ctx, "pangolin", 0, 10, "keyword"); err == nil {
		t.Fatal("message lookup error was silently omitted")
	}
}

// TestMailSearchPurges checks blocking a sender removes their mail.
func TestMailSearchPurges(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	d, err := f.client.store.Contacts.FindDetail(ctx, "email", "eve@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "pangolin"); len(ids) != 0 {
		t.Fatalf("blocked sender's mail searchable: %v", ids)
	}
	var n int
	_ = f.client.store.db.QueryRow(`SELECT count(*) FROM content_items WHERE kind = ?`, mailindex.Kind).Scan(&n)
	if n != 0 {
		t.Fatalf("%d mail items left in the index", n)
	}
}

// TestMailSearchAccessGate checks an account the agent may not read never shows.
func TestMailSearchAccessGate(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if !f.client.MailSearchAvailable(ctx) {
		t.Fatal("search should be available")
	}
	// The user withdraws approval of the read tool, exactly as for get_message.
	if _, err := f.policy.RevokeTool(ctx, "mail", OpGetMessage); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "pangolin"); len(ids) != 0 || f.client.MailSearchAvailable(ctx) {
		t.Fatalf("revoked read tool still searchable: %v", ids)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":1}`); err == nil {
		t.Fatal("get_message should be denied too")
	}
}

// TestMailSearchDisabledAccount checks a disabled account is not searched and
// that its mail comes back when it is enabled again.
func TestMailSearchDisabledAccount(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if err := f.store.SetEnabled(ctx, "mail", false); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "pangolin"); len(ids) != 0 {
		t.Fatalf("disabled account searchable: %v", ids)
	}
	if err := f.store.SetEnabled(ctx, "mail", true); err != nil {
		t.Fatal(err)
	}
	if ids := search(t, f, "pangolin"); len(ids) != 1 {
		t.Fatalf("enabled account: %v", ids)
	}
}

// TestMailSearchDeleteAccount checks deleting the account purges its chunks.
func TestMailSearchDeleteAccount(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if err := f.store.DeleteInstance(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = f.client.store.db.QueryRow(`SELECT count(*) FROM content_chunks`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d chunks left after deleting the account", n)
	}
}

// TestMailHitFields checks a hit carries the sender role and no extra text.
func TestMailHitFields(t *testing.T) {
	f := mailFixture(t)
	page, _ := f.client.SearchMail(context.Background(), "pangolin", 0, 10, "keyword")
	if len(page.Hits) != 1 || page.Hits[0].From != "eve@example.com" || page.Hits[0].Role != RoleContact ||
		!strings.Contains(page.Hits[0].Excerpt, "pangolin") || page.Hits[0].Subject != "Sub 1" {
		t.Fatalf("hit: %+v", page.Hits)
	}
}
