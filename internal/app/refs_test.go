// This file tests the reference cards through the running app: a contact and a
// logged message resolve to cards, quarantined mail and unknown items do not,
// and odd input is refused.
package app

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"

	"falco/internal/channel"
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
}
