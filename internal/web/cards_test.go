// Tests for the card endpoints: the frame page and its strict headers, the
// per-conversation list, and saved-template deletion.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/cards"
	"falco/internal/redact"
	"falco/internal/storage"
)

// cardServer builds a Server with one stored card and returns its ID.
func cardServer(t *testing.T) (*Server, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := cards.NewService(db, nil, nil, nil)
	c, err := svc.Show(ctx, strings.Repeat("a", 32), "", `<b>{{.t}}</b>`, 100, "Demo", []byte(`{"t":"<i>hi</i>"}`))
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{d: Deps{Cards: svc, Redactor: func() *redact.Redactor { return red }}}, c.ID
}

// TestCardFrame checks the frame is escaped, carries the card policy and is 404 for unknown IDs.
func TestCardFrame(t *testing.T) {
	s, id := cardServer(t)
	conv := strings.Repeat("a", 32)
	r := httptest.NewRequest("GET", "/api/conversations/"+conv+"/cards/"+id+"/frame", nil)
	r.SetPathValue("id", id)
	r.SetPathValue("cid", conv)
	w := httptest.NewRecorder()
	s.cardFrame(w, r)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "&lt;i&gt;hi&lt;/i&gt;") || strings.Contains(body, "<i>hi") {
		t.Fatalf("frame: %d %s", w.Code, body)
	}
	if w.Header().Get("Content-Security-Policy") != cards.FrameCSP || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("headers: %v", w.Header())
	}
	other := strings.Repeat("b", 32)
	r = httptest.NewRequest("GET", "/api/conversations/"+other+"/cards/"+id+"/frame", nil)
	r.SetPathValue("id", id)
	r.SetPathValue("cid", other)
	w = httptest.NewRecorder()
	s.cardFrame(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("another conversation's card: %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/api/conversations/"+conv+"/cards/zz/frame", nil)
	r.SetPathValue("id", "zz")
	r.SetPathValue("cid", conv)
	w = httptest.NewRecorder()
	s.cardFrame(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown: %d", w.Code)
	}
}

// TestListConversationCards checks the list is scoped to its conversation and hides template and data.
func TestListConversationCards(t *testing.T) {
	s, id := cardServer(t)
	for conv, want := range map[string]bool{strings.Repeat("a", 32): true, strings.Repeat("b", 32): false} {
		r := httptest.NewRequest("GET", "/api/conversations/"+conv+"/cards", nil)
		r.SetPathValue("id", conv)
		w := httptest.NewRecorder()
		s.listConversationCards(w, r)
		got := strings.Contains(w.Body.String(), id)
		if got != want || strings.Contains(w.Body.String(), "hi") {
			t.Fatalf("%s: %s", conv, w.Body.String())
		}
	}
}

// TestCardFrameMediaFetch checks the marker-less frame fetch is allowed only for a same-origin GET.
func TestCardFrameMediaFetch(t *testing.T) {
	s := &Server{}
	ok := httptest.NewRequest("GET", "/api/conversations/"+strings.Repeat("a", 32)+"/cards/"+strings.Repeat("c", 32)+"/frame", nil)
	ok.Header.Set("Sec-Fetch-Site", "same-origin")
	bad := httptest.NewRequest("GET", "/api/conversations/"+strings.Repeat("a", 32)+"/cards/"+strings.Repeat("c", 32)+"/frame", nil)
	bad.Header.Set("Sec-Fetch-Site", "cross-site")
	del := httptest.NewRequest("DELETE", "/api/conversations/x/cards/y/frame", nil)
	del.Header.Set("Sec-Fetch-Site", "same-origin")
	if !s.mediaFetch(ok) || s.mediaFetch(bad) || s.mediaFetch(del) {
		t.Fatal("frame fetch rules")
	}
}
