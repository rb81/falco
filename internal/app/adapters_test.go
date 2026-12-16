// This file tests the adapter pages API (GET /api/adapters) through the running
// app: a page exists only while a plugin of its adapter is installed, the
// required pages are always there, and adapters add notices to their own
// pages that go away when the cause is fixed. The rules are in docs/adapters.md.
package app

import (
	"net/http"
	"strings"
	"testing"
)

// adapterReply is the part of GET /api/adapters these tests read.
type adapterReply struct {
	Adapters []struct {
		Adapter string `json:"adapter"`
		ID      string `json:"id"`
		Layout  string `json:"layout"`
		Plugins int    `json:"plugins"`
		Notices []struct {
			ID     string `json:"id"`
			Plugin string `json:"plugin"`
		} `json:"notices"`
	} `json:"adapters"`
}

// pageIDs returns the ids of the pages in the reply, in order.
func (r adapterReply) pageIDs() string {
	ids := []string{}
	for _, a := range r.Adapters {
		ids = append(ids, a.ID)
	}
	return strings.Join(ids, ",")
}

// hasNotice reports whether the page has a notice with this id.
func (r adapterReply) hasNotice(page, id string) bool {
	for _, a := range r.Adapters {
		for _, n := range a.Notices {
			if a.ID == page && n.ID == id {
				return true
			}
		}
	}
	return false
}

// TestAdapterPagesFollowPlugins checks that pages appear with the first plugin
// of an adapter and disappear with the last one.
func TestAdapterPagesFollowPlugins(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	get := func() adapterReply {
		var r adapterReply
		decode(t, c.must(http.StatusOK, "GET", "/api/adapters", nil), &r)
		return r
	}

	// Fresh install: only the pages of the required plugins (and voice, which
	// ships its own).
	first := get()
	for _, want := range []string{"providers", "tools"} {
		if !strings.Contains(first.pageIDs(), want) {
			t.Fatalf("required page %q missing: %s", want, first.pageIDs())
		}
	}
	for _, not := range []string{"calendars", "channels"} {
		if strings.Contains(first.pageIDs(), not) {
			t.Fatalf("page %q must not exist without a plugin: %s", not, first.pageIDs())
		}
	}
	if first.Adapters[0].ID != "providers" || first.Adapters[0].Layout != "providers" || first.Adapters[0].Plugins < 1 {
		t.Fatalf("unexpected first page: %+v", first.Adapters[0])
	}

	// Installing a plugin adds its adapter's page; removing it takes it away.
	c.must(http.StatusNoContent, "POST", "/api/plugins/smtp/install", nil)
	if got := get(); !strings.Contains(got.pageIDs(), "channels") {
		t.Fatalf("the channels page must appear: %s", got.pageIDs())
	}
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/smtp", nil)
	if got := get(); strings.Contains(got.pageIDs(), "channels") {
		t.Fatalf("the channels page must go with its last plugin: %s", got.pageIDs())
	}

	// A required plugin cannot be removed, so its page stays.
	c.must(http.StatusConflict, "DELETE", "/api/plugins/mcp", nil)
	if got := get(); !strings.Contains(got.pageIDs(), "tools") {
		t.Fatalf("the tools page must stay: %s", got.pageIDs())
	}
}

// TestAdapterNotices checks the notices the channel adapter adds to its page:
// "who is me" until a contact is marked, and a guardian request in the section
// of a receiving plugin until a guardian model is set.
func TestAdapterNotices(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	get := func() adapterReply {
		var r adapterReply
		decode(t, c.must(http.StatusOK, "GET", "/api/adapters", nil), &r)
		return r
	}

	c.must(http.StatusNoContent, "POST", "/api/plugins/imap/install", nil)
	if !get().hasNotice("channels", "who-is-me") {
		t.Fatal("the who-is-me notice must show while no contact is marked")
	}
	if get().hasNotice("channels", "guardian-imap") {
		t.Fatal("no guardian notice without an account that receives")
	}
	body := map[string]any{"id": "inbox", "name": "Inbox", "plugin_id": "imap", "approve": true,
		"settings": map[string]any{"host": "mail.invalid", "port": 993, "security": "tls", "username": "me", "password": "pw"}}
	c.must(http.StatusCreated, "POST", "/api/channels", body)
	got := get()
	if !got.hasNotice("channels", "guardian-imap") {
		t.Fatalf("a receiving account without a guardian model must raise the notice: %+v", got)
	}
	for _, a := range got.Adapters {
		for _, n := range a.Notices {
			if n.ID == "guardian-imap" && n.Plugin != "imap" {
				t.Fatalf("the guardian notice belongs in the receiving plugin's section: %+v", n)
			}
		}
	}

	var made struct {
		ID int64 `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/people", map[string]any{"name": "Me", "is_me": true}), &made)
	if get().hasNotice("channels", "who-is-me") {
		t.Fatal("the who-is-me notice must go once a contact is marked")
	}
}
