// This file tests the reference cards through the running app: a contact and a
// logged message resolve to cards, quarantined mail and unknown items do not,
// and odd input is refused.
package app

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/attachments"
	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/refs"
	"falco/internal/storage"
)

// TestRefCards checks the cards the chat can show.
func TestRefCards(t *testing.T) {
	dir := t.TempDir()
	s := startApp(t, dir)
	c := s.c
	c.login(true)

	var person struct {
		ID int64 `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/people", map[string]any{"name": "Ada Lovelace", "notes": "Met at the conference."}), &person)
	var card struct {
		Type, ID, Title, Body string
	}
	decode(t, c.must(http.StatusOK, "GET", "/api/refs/contact/"+strconv.FormatInt(person.ID, 10), nil), &card)
	if card.Type != "contact" || card.Title != "Ada Lovelace" || card.Body != "Met at the conference." {
		t.Fatalf("contact card: %+v", card)
	}
	for _, path := range []string{"/api/refs/contact/9999", "/api/refs/bogus/1", "/api/refs/contact/a%2Fb", "/api/refs/message/0", "/api/refs/file/zzz"} {
		c.must(http.StatusNotFound, "GET", path, nil)
	}
	s.stop(t)

	// Messages are written straight to the log, as the receiver would.
	db, err := storage.Open(context.Background(), filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := channel.NewStore(db)
	mk := func(dir, status string) int64 {
		id, err := store.CreateMessage(context.Background(), channel.Message{
			PluginID: "p", InstanceID: "i", Direction: dir, Status: status, Subject: "Lunch?", Body: "Noon works.",
			Recipients:     []channel.Recipient{{Identifier: "a@example.org", IdentifierType: "email", Role: map[string]string{"in": "from", "out": "to"}[dir]}},
			IdempotencyKey: channel.NewKey(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	got, quarantined, sent := mk("in", channel.MsgReceived), mk("in", channel.MsgQuarantined), mk("out", channel.MsgSent)
	db.Close()

	s = startApp(t, dir)
	defer s.stop(t)
	c = s.c
	c.login(false)
	decode(t, c.must(http.StatusOK, "GET", "/api/refs/message/"+strconv.FormatInt(got, 10), nil), &card)
	if card.Title != "Lunch?" || card.Body != "Noon works." {
		t.Fatalf("message card: %+v", card)
	}
	c.must(http.StatusOK, "GET", "/api/refs/message/"+strconv.FormatInt(sent, 10), nil)
	c.must(http.StatusNotFound, "GET", "/api/refs/message/"+strconv.FormatInt(quarantined, 10), nil)
	book := contacts.New(s.app.db)
	d, _, err := book.Touch(context.Background(), "p", "i", "email", "a@example.org", "", contacts.SourceUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := book.SetDetail(context.Background(), d.ID, contacts.Blocked, false); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusNotFound, "GET", "/api/refs/message/"+strconv.FormatInt(got, 10), nil)
	c.must(http.StatusOK, "GET", "/api/refs/message/"+strconv.FormatInt(sent, 10), nil)
}

// TestQuietEventsStayOutOfTheList checks a chat started by an event is hidden
// until the agent says something, and that the NO_REPLY sentinel never counts.
func TestQuietEventsStayOutOfTheList(t *testing.T) {
	ctx := context.Background()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	db := s.app.db
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.SendEvent(ctx, db, id, "A new message arrived."); err != nil {
		t.Fatal(err)
	}
	listed := func() bool { return strings.Contains(c.must(http.StatusOK, "GET", "/api/conversations", nil), id) }
	if listed() {
		t.Fatal("an event chat with no reply was listed")
	}
	turn := func(content string) {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at) VALUES (?, 'assistant', ?, '2026-01-01T00:00:00Z')`, id, content); err != nil {
			t.Fatal(err)
		}
	}
	turn("NO_REPLY")
	if listed() {
		t.Fatal("a NO_REPLY chat was listed")
	}
	turn("Ann asked about lunch; I replied.")
	if !listed() {
		t.Fatal("a chat with a real reply was hidden")
	}
	// An ordinary new chat is never hidden.
	var conv struct {
		ID string `json:"id"`
	}
	decode(t, c.must(http.StatusCreated, "POST", "/api/conversations", nil), &conv)
	if !strings.Contains(c.must(http.StatusOK, "GET", "/api/conversations", nil), conv.ID) {
		t.Fatal("a new chat was hidden")
	}
}

// TestFileRefResolvesLibraryFiles checks the file ref also finds a Library
// file by id (the agent cites those too), and still reports unknown ids.
func TestFileRefResolvesLibraryFiles(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lib := library.New(db)
	f, _, err := lib.Add(ctx, "notes.txt", []byte("hello world"), "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := fileCard(ctx, nil, lib, f.ID)
	if err != nil || c.Title != "notes.txt" || c.Subtitle != "Library file" || c.Media == nil || c.Media.Kind != "file" {
		t.Fatalf("library card: %+v, %v", c, err)
	}
	if c.Media.URL != "/api/library/"+f.ID+"/content" || c.Media.PreviewURL != c.Media.URL+"?view=1" {
		t.Fatalf("library links: %+v", c.Media)
	}
	if _, err := fileCard(ctx, nil, lib, "nope"); !errors.Is(err, refs.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := fileCard(ctx, nil, nil, f.ID); !errors.Is(err, refs.ErrNotFound) {
		t.Fatalf("no library: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO attachments(id, conversation_id, name, kind, mime, size, sha256, data, created_at)
		VALUES (?, 'c1', 'collision.png', 'image', 'image/png', 1, ?, x'01', 'now')`, f.ID, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := fileCard(ctx, attachments.NewStore(db, nil), lib, f.ID); !errors.Is(err, refs.ErrNotFound) {
		t.Fatalf("ambiguous file id: %v", err)
	}
}
