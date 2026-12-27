// This file tests the web API for tasks, the contact book, message review and
// timers through the running app: happy paths, bad input, unknown ids, paging
// and the rule that every endpoint needs a login.
package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"falco/internal/contacts"
	"falco/internal/timers"
)

// decode parses a JSON reply into out.
func decode(t *testing.T, text string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
}

// TestAPIRequiresLogin checks that every endpoint covered here refuses a
// caller without a session, and a changing call without the CSRF token.
func TestAPIRequiresLogin(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	marker := map[string]string{"X-Falco-Request": "1", "Origin": c.origin, "Content-Type": "application/json"}
	calls := [][2]string{
		{"GET", "/api/workers"}, {"GET", "/api/workers/abc"}, {"POST", "/api/workers/abc/stop"},
		{"POST", "/api/workers/abc/guidance"}, {"GET", "/api/status"}, {"GET", "/api/people"}, {"POST", "/api/people"},
		{"GET", "/api/contact-changes"}, {"GET", "/api/channel-messages"}, {"POST", "/api/channel-messages/1/discard"},
		{"POST", "/api/channel-messages/1/release"}, {"GET", "/api/timers"}, {"DELETE", "/api/timers/1"},
		{"POST", "/api/timers/1/replacement-preview"}, {"POST", "/api/timers/1/replace"},
		{"POST", "/api/timers/1/delete"},
	}
	for _, call := range calls {
		if res, _ := c.raw(call[0], call[1], marker, "{}"); res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous: %d", call[0], call[1], res.StatusCode)
		}
	}
	c.login(true)
	if res, _ := c.raw("POST", "/api/people", marker, `{"name":"X"}`); res.StatusCode != http.StatusForbidden {
		t.Errorf("create without CSRF token: %d", res.StatusCode)
	}
}

// TestTasksAPI walks the task endpoints with two running tasks: list, paging,
// search and filter, detail, guidance, stop, the status summary and bad ids.
func TestTasksAPI(t *testing.T) {
	sc, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	defer sc.free()
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	chat(t, c, "SCENARIO:block first")
	chat(t, c, "SCENARIO:block second")
	eventually(t, "two running tasks", func() bool {
		n := 0
		for _, w := range workerList(t, c) {
			if w.Status == "running" {
				n++
			}
		}
		return n == 2
	})

	type page struct {
		Workers []struct {
			ID     string `json:"id"`
			Number int64  `json:"number"`
			Status string `json:"status"`
		} `json:"workers"`
		More  bool `json:"more"`
		Total int  `json:"total"`
	}
	var first, second page
	decode(t, c.must(http.StatusOK, "GET", "/api/workers?limit=1", nil), &first)
	decode(t, c.must(http.StatusOK, "GET", "/api/workers?limit=1&offset=1", nil), &second)
	if len(first.Workers) != 1 || !first.More || len(second.Workers) != 1 || second.More || first.Total != 2 || second.Total != 2 {
		t.Fatalf("paging: %+v %+v", first, second)
	}
	if first.Workers[0].Number <= second.Workers[0].Number {
		t.Fatalf("newest task must come first: %+v %+v", first, second)
	}
	var all page
	decode(t, c.must(http.StatusOK, "GET", "/api/workers?status=active", nil), &all)
	if len(all.Workers) != 2 || all.More {
		t.Fatalf("active filter: %+v", all)
	}
	c.must(http.StatusOK, "GET", "/api/workers?limit=0&offset=-5", nil)

	id := first.Workers[0].ID
	var detail struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/workers/"+id, nil), &detail)
	if detail.ID != id || detail.Status != "running" {
		t.Fatalf("detail: %+v", detail)
	}
	c.must(http.StatusOK, "GET", "/api/workers/"+id+"/logs", nil)
	for _, p := range []string{"/api/workers/missing", "/api/workers/missing/logs", "/api/workers/bad%20id"} {
		c.must(http.StatusNotFound, "GET", p, nil)
	}

	// Guidance: validated, then queued; unknown tasks are not found.
	c.must(http.StatusBadRequest, "POST", "/api/workers/"+id+"/guidance", map[string]string{"text": "  "})
	c.must(http.StatusBadRequest, "POST", "/api/workers/"+id+"/guidance", map[string]string{"text": strings.Repeat("a", maxGuidance+1)})
	c.must(http.StatusAccepted, "POST", "/api/workers/"+id+"/guidance", map[string]string{"text": "narrow it down"})
	c.must(http.StatusNotFound, "POST", "/api/workers/missing/guidance", map[string]string{"text": "hi"})

	// Status counts the running tasks.
	var st struct {
		Active  int            `json:"active_tasks"`
		Workers map[string]int `json:"workers"`
		Review  map[string]int `json:"review"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/status", nil), &st)
	if st.Active != 2 || st.Workers["running"] != 2 || st.Review["held"] != 0 {
		t.Fatalf("status: %+v", st)
	}

	// Stop asks the task to stop; unknown tasks are not found.
	c.must(http.StatusNotFound, "POST", "/api/workers/missing/stop", nil)
	c.must(http.StatusAccepted, "POST", "/api/workers/"+id+"/stop", nil)
	sc.free()
	eventually(t, "tasks finished", func() bool {
		for _, w := range workerList(t, c) {
			if w.Status == "running" || w.Status == "queued" {
				return false
			}
		}
		return true
	})
	c.must(http.StatusConflict, "POST", "/api/workers/"+id+"/stop", nil)
	c.must(http.StatusConflict, "POST", "/api/workers/"+id+"/guidance", map[string]string{"text": "too late"})
}

// maxGuidance mirrors the guidance size limit documented by the API (4096 bytes).
const maxGuidance = 4096

// TestContactsAPI checks list paging and filters, validation and unknown ids.
func TestContactsAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	ctx := context.Background()

	for _, name := range []string{"Ann", "Bob", "Cy"} {
		c.must(http.StatusCreated, "POST", "/api/people", map[string]any{"name": name})
	}
	type page struct {
		People []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"people"`
		More bool `json:"more"`
	}
	var p1, p2 page
	decode(t, c.must(http.StatusOK, "GET", "/api/people?limit=2", nil), &p1)
	decode(t, c.must(http.StatusOK, "GET", "/api/people?limit=2&offset=2", nil), &p2)
	if len(p1.People) != 2 || !p1.More || len(p2.People) != 1 || p2.More || p2.People[0].Name != "Cy" {
		t.Fatalf("paging: %+v %+v", p1, p2)
	}

	// A status filter must page over matching people, not over all people.
	if _, _, err := s.app.channel.Records().Contacts.Touch(ctx, "smtp", "mail", "email", "zed@example.org", "Zed", contacts.SourceInbound); err != nil {
		t.Fatal(err)
	}
	var pending page
	decode(t, c.must(http.StatusOK, "GET", "/api/people?status=pending&limit=1", nil), &pending)
	if len(pending.People) != 1 || pending.People[0].Name != "Zed" || pending.More {
		t.Fatalf("pending filter: %+v", pending)
	}

	// Validation, unknown ids and bad paths.
	c.must(http.StatusBadRequest, "POST", "/api/people", map[string]any{"bogus": 1})
	c.must(http.StatusNotFound, "PUT", "/api/people/9999", map[string]any{"name": "Nobody"})
	c.must(http.StatusNotFound, "DELETE", "/api/people/9999", nil)
	c.must(http.StatusNotFound, "DELETE", "/api/people/abc", nil)
	c.must(http.StatusNotFound, "POST", "/api/people/9999/details", map[string]any{"identifier_type": "email", "identifier": "a@b.example"})
	c.must(http.StatusBadRequest, "POST", "/api/people/"+strconv.FormatInt(p1.People[0].ID, 10)+"/details", map[string]any{"identifier_type": "email", "identifier": "nope"})
	c.must(http.StatusNotFound, "PUT", "/api/details/9999", map[string]any{"label": "x"})
	c.must(http.StatusNotFound, "DELETE", "/api/details/9999", nil)
	c.must(http.StatusNotFound, "POST", "/api/contact-changes/9999/approve", nil)
	c.must(http.StatusNotFound, "POST", "/api/contact-changes/9999/reject", nil)
	c.must(http.StatusNotFound, "POST", "/api/contact-changes/abc/approve", nil)
}

// TestReviewAPI covers held messages: listing by status, discarding, and
// unknown or repeated requests. Quarantined messages follow the same endpoints.
func TestReviewAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	c.must(http.StatusNoContent, "POST", "/api/plugins/smtp/install", nil)
	c.must(http.StatusCreated, "POST", "/api/channels", map[string]any{"id": "mail", "name": "Mail", "plugin_id": "smtp", "approve": true, "access": "send",
		"settings": map[string]any{"host": "mail.invalid", "port": 465, "security": "tls", "username": "me", "password": "pw", "from_address": "me@example.com"}})
	if out, err := s.app.channel.Perform(context.Background(), "mail", "send",
		[]byte(`{"recipients":[{"identifier":"bob@example.org","role":"to"}],"subject":"Hi","body":"Hello"}`), "k1"); err != nil || !strings.Contains(out, "held") {
		t.Fatalf("send: %q %v", out, err)
	}
	var list struct {
		Messages []struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"messages"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/channel-messages?status=held", nil), &list)
	if len(list.Messages) != 1 || list.Messages[0].Status != "held" {
		t.Fatalf("held: %+v", list)
	}
	id := strconv.FormatInt(list.Messages[0].ID, 10)
	var st struct {
		Review map[string]int `json:"review"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/status", nil), &st)
	if st.Review["held"] != 1 || st.Review["quarantined"] != 0 {
		t.Fatalf("review counts: %+v", st)
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/channel-messages?status=quarantined", nil), &list)
	if len(list.Messages) != 0 {
		t.Fatalf("quarantined: %+v", list)
	}

	c.must(http.StatusNotFound, "POST", "/api/channel-messages/9999/release", map[string]any{})
	c.must(http.StatusNotFound, "POST", "/api/channel-messages/9999/discard", nil)
	c.must(http.StatusNotFound, "POST", "/api/channel-messages/abc/discard", nil)
	c.must(http.StatusBadRequest, "POST", "/api/channel-messages/"+id+"/release", map[string]any{"bogus": 1})
	if got := c.must(http.StatusOK, "POST", "/api/channel-messages/"+id+"/discard", nil); !strings.Contains(got, `"discarded"`) {
		t.Fatalf("discard: %s", got)
	}
	c.must(http.StatusConflict, "POST", "/api/channel-messages/"+id+"/discard", nil)
	c.must(http.StatusConflict, "POST", "/api/channel-messages/"+id+"/release", map[string]any{})
	decode(t, c.must(http.StatusOK, "GET", "/api/status", nil), &st)
	if st.Review["held"] != 0 {
		t.Fatalf("review counts after discard: %+v", st)
	}
}

// TestTimersAPI covers listing, the pending filter, cancelling, and unknown ids.
func TestTimersAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	mk := func(title string) string {
		tm, err := s.app.timers.Create(context.Background(), timers.CreateInput{ConversationID: "c1", Title: title, Text: "x", RunAt: time.Now().Add(time.Hour), CreatedBy: "user"})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(tm.ID, 10)
	}
	a, b := mk("one"), mk("two")
	c.must(http.StatusNoContent, "DELETE", "/api/timers/"+a, nil)

	var all, pending struct {
		Timers []struct {
			Title string `json:"title"`
		} `json:"timers"`
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/timers", nil), &all)
	decode(t, c.must(http.StatusOK, "GET", "/api/timers?pending=1", nil), &pending)
	if len(all.Timers) != 2 || len(pending.Timers) != 1 || pending.Timers[0].Title != "two" {
		t.Fatalf("lists: %+v %+v", all, pending)
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/timers?limit=1", nil), &all)
	if len(all.Timers) != 1 {
		t.Fatalf("limit: %+v", all)
	}
	c.must(http.StatusConflict, "DELETE", "/api/timers/"+a, nil)
	c.must(http.StatusNotFound, "DELETE", "/api/timers/9999", nil)
	c.must(http.StatusNotFound, "DELETE", "/api/timers/abc", nil)
	c.must(http.StatusNoContent, "DELETE", "/api/timers/"+b, nil)
}
