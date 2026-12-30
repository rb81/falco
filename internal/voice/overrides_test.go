// These tests cover the full-name override keys: their shape, the resolution
// of a key to one model's source, the rewriting of legacy bare source ids and
// the engine choice saved on a plugin's instance.
package voice

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/storage"
)

// TestOverrideKeyShapes checks the key format and its validation.
func TestOverrideKeyShapes(t *testing.T) {
	flat, _ := ModelFor(voiceFor(nil), "")
	engine, _ := ModelFor(engineVoice(), "qa")
	if k := OverrideKey("p", flat, "main"); k != "p/main" {
		t.Errorf("flat key = %q", k)
	}
	if k := OverrideKey("p", engine, "main"); k != "p/qa/main" {
		t.Errorf("engine key = %q", k)
	}
	for _, key := range []string{"p/main", "p/qa/main", "tts-local/kokoro/model"} {
		if !validOverrideKey(key) {
			t.Errorf("%q rejected", key)
		}
	}
	for _, key := range []string{"", "main", "p", "p/qa/main/extra", "p//main", "p/../main", "P/main", "p/main/"} {
		if validOverrideKey(key) {
			t.Errorf("%q accepted", key)
		}
	}
}

// testPlugins returns the installed plugins of the override tests: a flat TTS
// plugin "p" with one source "main", an STT plugin "s" without sources and the
// multi-engine plugin "e" whose two engines both have a source "main".
func testPlugins() []plugins.Plugin {
	flat := voiceFor(nil)
	multi := engineVoice()
	return []plugins.Plugin{
		{ID: "p", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: flat}},
		{ID: "s", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: &pluginmeta.Voice{Kind: "stt"}}},
		{ID: "e", Adapter: Adapter, Meta: pluginmeta.Metadata{Voice: multi}},
	}
}

// TestResolveOverride checks that a full key names exactly one model's source.
func TestResolveOverride(t *testing.T) {
	list := testPlugins()
	if _, m, src, ok := resolveOverride(list, "p/main"); !ok || m.Engine != "" || src.ID != "main" {
		t.Errorf("flat key: ok=%v m=%+v src=%+v", ok, m, src)
	}
	if _, m, _, ok := resolveOverride(list, "e/qa/main"); !ok || m.Engine != "qa" {
		t.Errorf("engine key: ok=%v m=%+v", ok, m)
	}
	for _, key := range []string{"p/zzz", "e/main", "e/zzz/main", "zzz/main", "p/qa/main", "main"} {
		if _, _, _, ok := resolveOverride(list, key); ok {
			t.Errorf("%q resolved", key)
		}
	}
}

// TestNormalizeOverrides checks the legacy rewriting: full keys pass through,
// a bare id that names exactly one source is rewritten, and ambiguous or
// unknown bare ids are dropped.
func TestNormalizeOverrides(t *testing.T) {
	list := testPlugins()
	in := map[string]string{
		"p/main":    "https://full.example.com/",    // full key: kept
		"e/qa/main": "https://engine.example.com/",  // full engine key: kept
		"gone/x":    "https://gone.example.com/",    // full key, plugin not installed: kept
		"main":      "https://legacy.example.com/",  // ambiguous (p and both e engines): dropped
		"zzz":       "https://unknown.example.com/", // unknown: dropped
	}
	got := NormalizeOverrides(list, in)
	if len(got) != 3 || got["p/main"] == "" || got["e/qa/main"] == "" || got["gone/x"] == "" {
		t.Errorf("normalized: %+v", got)
	}
	// A bare id that names exactly one source is rewritten to its full key.
	one := NormalizeOverrides(list[:2], map[string]string{"main": "https://legacy.example.com/"})
	if len(one) != 1 || one["p/main"] != "https://legacy.example.com/" {
		t.Errorf("rewritten: %+v", one)
	}
}

// recordStore is an engineStore that records the settings write of SetEngine.
type recordStore struct {
	engineStore
	savedInstance string
	savedSettings map[string]any
}

func (s *recordStore) UpdateSettings(_ context.Context, instanceID string, settings map[string]any, _ []string, _, _ *bool) (plugins.Instance, error) {
	s.savedInstance = instanceID
	s.savedSettings = settings
	return plugins.Instance{ID: instanceID}, nil
}

// TestSetEngine checks that the engine choice is written to the first enabled
// instance's setting and that a saved voice the new engine lacks is cleared.
func TestSetEngine(t *testing.T) {
	ctx := context.Background()
	store := &recordStore{engineStore: engineStore{voice: engineVoice(),
		instances: []plugins.Instance{{ID: "i1", Enabled: false}, {ID: "i2", Enabled: true, Settings: map[string]any{"engine": "qa"}}}}}
	s := &Service{Client: NewClient(&fakeEngine{}, store), Prefs: NewPrefsStore(testDB(t)), Modes: NewModes()}

	// The choice goes to the first ENABLED instance, through UpdateSettings.
	if err := s.SetEngine(ctx, "p", "fast"); err != nil {
		t.Fatalf("set engine: %v", err)
	}
	if store.savedInstance != "i2" || store.savedSettings["engine"] != "fast" {
		t.Errorf("saved %q %+v", store.savedInstance, store.savedSettings)
	}

	// A saved voice the new engine offers is kept; one it lacks is cleared.
	if err := s.Prefs.Save(ctx, Prefs{TTSPlugin: "p", TTSVoice: "vfast", Speed: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEngine(ctx, "p", "fast"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Prefs.Get(ctx); got.TTSVoice != "vfast" {
		t.Errorf("offered voice cleared: %+v", got)
	}
	if err := s.SetEngine(ctx, "p", "qa"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Prefs.Get(ctx); got.TTSVoice != "" {
		t.Errorf("unoffered voice kept: %+v", got)
	}

	// Unknown engines, flat plugins, unknown plugins and plugins without an
	// enabled instance are refused.
	if err := s.SetEngine(ctx, "p", "zzz"); !errors.Is(err, ErrBadPrefs) {
		t.Errorf("unknown engine: %v", err)
	}
	flat := &recordStore{engineStore: engineStore{voice: voiceFor(nil),
		instances: []plugins.Instance{{ID: "i", Enabled: true}}}}
	sFlat := &Service{Client: NewClient(&fakeEngine{}, flat), Prefs: NewPrefsStore(testDB(t)), Modes: NewModes()}
	if err := sFlat.SetEngine(ctx, "p", "qa"); !errors.Is(err, ErrBadPrefs) {
		t.Errorf("flat plugin: %v", err)
	}
	if err := s.SetEngine(ctx, "zzz", "qa"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown plugin: %v", err)
	}
	none := &recordStore{engineStore: engineStore{voice: engineVoice(),
		instances: []plugins.Instance{{ID: "i", Enabled: false}}}}
	sNone := &Service{Client: NewClient(&fakeEngine{}, none), Prefs: NewPrefsStore(testDB(t)), Modes: NewModes()}
	if err := sNone.SetEngine(ctx, "p", "qa"); !errors.Is(err, ErrBadPrefs) {
		t.Errorf("no enabled instance: %v", err)
	}
}

// testDB opens a fresh preferences database for a test.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
