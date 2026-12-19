// These tests run a small calendar-adapter plugin that declares a card type.
// They check that its card is resolved and bounded, that a missing item, an
// undeclared type, a disabled instance and a hostile reply all give no card,
// and that the agent note names only declared types.
package pluginrefs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/refs"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

// notesPlugin answers ref for the type "note": id "1" is a normal card, "2"
// is missing, "3" carries extra keys and a huge body, "4" has no title, "5"
// fails, and anything else is missing.
const notesPlugin = `/*
---
id: notes-demo
name: Notes demo
version: 1.0.0
adapter: calendar
purpose: Show notes as cards.
permissions:
  helpers: [log]
refs:
  - { type: note, name: Note }
---
*/
export default {
  async ref(req) {
    if (req.type !== "note") throw new Error("ref_not_found: type");
    switch (req.id) {
      case "1": return { card: { title: "Buy milk", subtitle: "Home", fields: [{ label: "Due", value: "Friday" }], body: "Two litres." } };
      case "3": return { card: { title: "Big", body: "x".repeat(50000), media: { url: "https://example.org/x.png" }, html: "<b>" } };
      case "4": return { card: { title: "  " } };
      case "5": throw new Error("boom");
      default: throw new Error("ref_not_found: no such note");
    }
  },
};
`

var testEngine *pluginrt.WazeroEngine

// TestMain shares one plugin engine across the tests.
func TestMain(m *testing.M) {
	ctx := context.Background()
	e, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		panic(err)
	}
	testEngine = e
	code := m.Run()
	_ = e.Close(ctx)
	os.Exit(code)
}

// setup installs the plugin and one enabled instance.
func setup(t *testing.T) (*Resolver, *plugins.Store) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	p, err := store.InstallBuiltIn(ctx, notesPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "notes", PluginID: p.ID, PluginVersion: p.Version, Name: "Notes", Enabled: true, Deletable: true,
		Access: "read", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	return New(testEngine, store, nil), store
}

// TestResolve covers the card, the bounds and every refusal.
func TestResolve(t *testing.T) {
	r, store := setup(t)
	ctx := context.Background()

	c, err := r.Resolve(ctx, "note", "1")
	if err != nil || c.Title != "Buy milk" || c.Name != "Note" || len(c.Fields) != 1 || c.Body != "Two litres." {
		t.Fatalf("card: %+v %v", c, err)
	}
	for _, tc := range []struct{ typ, id string }{{"note", "2"}, {"note", "9"}, {"other", "1"}, {"contact", "1"}} {
		if _, err := r.Resolve(ctx, tc.typ, tc.id); !errors.Is(err, refs.ErrNotFound) {
			t.Errorf("%s/%s: %v", tc.typ, tc.id, err)
		}
	}
	for _, id := range []string{"4", "5"} {
		if c, err := r.Resolve(ctx, "note", id); err == nil || errors.Is(err, refs.ErrNotFound) {
			t.Errorf("id %s should fail as an error, got %+v %v", id, c, err)
		}
	}
	// The registry bounds a long body and nothing but the fixed shape survives.
	reg := refs.New()
	reg.SetFallback(r.Resolve)
	big, err := reg.Resolve(ctx, "note", "3")
	if err != nil || !big.Truncated || len(big.Body) > refs.MaxBody+4 || big.Media != nil {
		t.Fatalf("big card: truncated=%v len=%d media=%v err=%v", big.Truncated, len(big.Body), big.Media, err)
	}
	// A core type is never sent to a plugin, even if one declared it.
	reg.Register("contact", func(context.Context, string) (refs.Card, error) { return refs.Card{Title: "core"}, nil })
	if c, _ := reg.Resolve(ctx, "contact", "1"); c.Title != "core" {
		t.Fatalf("core type replaced: %+v", c)
	}

	if err := store.SetEnabled(ctx, "notes", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(ctx, "note", "1"); !errors.Is(err, refs.ErrNotFound) {
		t.Fatalf("disabled instance: %v", err)
	}
}

// TestNote checks the agent note lists only declared types.
func TestNote(t *testing.T) {
	_, store := setup(t)
	p, err := store.GetPlugin(context.Background(), "notes-demo", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	n := Note(p.Meta)
	if !strings.Contains(n, "note (Note)") || !strings.Contains(n, "ref:TYPE/ID") {
		t.Fatalf("note: %q", n)
	}
	p.Meta.Refs = nil
	if Note(p.Meta) != "" {
		t.Fatal("note for a plugin with no refs")
	}
}
