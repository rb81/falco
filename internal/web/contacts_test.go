// Tests for the contact book endpoints added for the person pages: reading
// one person with their details.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

// contactsServer builds a Server whose contact book lives in a fresh database.
func contactsServer(t *testing.T) (*Server, *http.ServeMux, *channel.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	records := channel.NewStore(db)
	client := channel.New(rejectReleaseEngine{}, store, toolpolicy.NewStore(db), records, channel.Options{})
	s := &Server{d: Deps{Channel: client}}
	m := http.NewServeMux()
	s.contactRoutes(m)
	return s, m, records
}

// TestGetPerson reads one person through the new endpoint, with details, and
// refuses an id that is not a number or not in the book.
func TestGetPerson(t *testing.T) {
	ctx := context.Background()
	_, m, records := contactsServer(t)
	p, err := records.Contacts.CreatePerson(ctx, contacts.PersonInput{Name: "Ada", Group: "Friends"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Contacts.AddDetail(ctx, p.ID, contacts.DetailInput{Type: "email", Identifier: "ada@example.com", Label: "home", Source: contacts.SourceUser}); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest("GET", "/api/people/"+strconv.FormatInt(p.ID, 10), nil)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("get person: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{`"Ada"`, `"Friends"`, "ada@example.com", `"home"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("get person reply misses %s: %s", want, body)
		}
	}

	for _, path := range []string{"/api/people/999999", "/api/people/notanumber"} {
		r := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET %s: expected 404, got %d %s", path, w.Code, w.Body.String())
		}
	}
}
