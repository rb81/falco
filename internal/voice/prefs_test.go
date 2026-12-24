// This file tests the voice preferences store: the enabled switch round-trip,
// the saved flag and the default recognition model that must never replace a
// saved choice.
package voice

import (
	"context"
	"path/filepath"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/storage"
)

// recStore holds one recognition plugin that declares itself recommended.
type recStore struct {
	fakeStore
}

// Latest returns the recommended recognition plugin for id "s".
func (s recStore) Latest(_ context.Context, id string) (plugins.Plugin, error) {
	if id != "s" {
		return plugins.Plugin{}, plugins.ErrNotFound
	}
	return plugins.Plugin{ID: "s", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{Kind: "stt", Recommended: true}}}, nil
}

// ListPlugins returns the recognition plugin.
func (s recStore) ListPlugins(ctx context.Context, _ string) ([]plugins.Plugin, error) {
	p, _ := s.Latest(ctx, "s")
	return []plugins.Plugin{p}, nil
}

// newPrefsService builds a service over a real database with one recommended
// recognition plugin installed.
func newPrefsService(t *testing.T) *Service {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Service{Client: NewClient(&fakeEngine{}, recStore{}), Prefs: NewPrefsStore(db)}
}

// TestPrefsEnabledRoundTrip saves the switch both ways and reads it back; a
// fresh database reports voice mode off.
func TestPrefsEnabledRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newPrefsService(t)
	if got, _ := s.Prefs.Get(ctx); got.Enabled {
		t.Fatal("fresh database must start with voice mode off")
	}
	for _, want := range []bool{true, false, true} {
		if err := s.Prefs.Save(ctx, Prefs{Speed: 1, Enabled: want}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Prefs.Get(ctx); err != nil || got.Enabled != want {
			t.Fatalf("enabled = %v, want %v (%v)", got.Enabled, want, err)
		}
	}
}

// TestPrefsSavedFlag reports whether any choice was ever saved.
func TestPrefsSavedFlag(t *testing.T) {
	ctx := context.Background()
	s := newPrefsService(t)
	if saved, err := s.Prefs.Saved(ctx); err != nil || saved {
		t.Fatalf("saved = %v, want false (%v)", saved, err)
	}
	if err := s.Prefs.Save(ctx, Prefs{Speed: 1}); err != nil {
		t.Fatal(err)
	}
	if saved, err := s.Prefs.Saved(ctx); err != nil || !saved {
		t.Fatalf("saved = %v, want true (%v)", saved, err)
	}
}

// TestWithDefaultsNeverReplacesSavedChoice is the regression test for the
// overwritten "None": before the first save the recommended recognition model
// is offered; after saving "no recognition" it stays empty.
func TestWithDefaultsNeverReplacesSavedChoice(t *testing.T) {
	ctx := context.Background()
	s := newPrefsService(t)
	prefs, _ := s.Prefs.Get(ctx)
	if got := s.WithDefaults(ctx, prefs); got.STTPlugin != "s" {
		t.Fatalf("default before first save = %q, want %q", got.STTPlugin, "s")
	}
	// The user saves "no recognition" (and voice mode off).
	if err := s.Prefs.Save(ctx, Prefs{Speed: 1, STTPlugin: "", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	prefs, _ = s.Prefs.Get(ctx)
	if got := s.WithDefaults(ctx, prefs); got.STTPlugin != "" {
		t.Fatalf("saved choice overwritten: stt_plugin = %q, want empty", got.STTPlugin)
	}
	// A saved choice of a model is kept as it is, too.
	if err := s.Prefs.Save(ctx, Prefs{Speed: 1, STTPlugin: "s", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	prefs, _ = s.Prefs.Get(ctx)
	if got := s.WithDefaults(ctx, prefs); got.STTPlugin != "s" || !got.Enabled {
		t.Fatalf("saved choice changed: %+v", got)
	}
}
