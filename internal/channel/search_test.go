// Tests for mail search through the adapter: that only accepted mail is
// searchable, that release and rejection take effect at once, that an account
// the agent may not read never shows, and that quarantined text never appears
// in any search path.
package channel

import (
	"context"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/mailindex"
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
