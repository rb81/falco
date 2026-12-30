// These tests cover the local-voice consolidation at startup: installing the
// consolidated plugins for an existing user, moving the retired plugins'
// downloaded models into the new engine folders and clearing voice choices
// that name a retired plugin.
package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/voice"
)

// newMigrationFixture builds a store, catalog and prefs store over a fresh
// database, plus a cache root.
func newMigrationFixture(t *testing.T) (*plugins.Store, *bundled.Catalog, *voice.PrefsStore, string, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st := plugins.NewStore(db, sec, skills.New(db))
	cat, err := bundled.NewCatalog(st)
	if err != nil {
		t.Fatal(err)
	}
	return st, cat, voice.NewPrefsStore(db), filepath.Join(dir, "voice"), db
}

// retiredSource builds a minimal installable source for a retired voice
// plugin id, so the migration tests do not depend on the retired plugins'
// removed sources. The migration only checks that the plugin is installed.
func retiredSource(id, kind string) string {
	sum := strings.Repeat("0123456789abcdef", 4)
	voices := ""
	if kind == "tts" {
		voices = "  voices:\n    - { id: one, label: One, gender: female, language: en-US }\n"
	}
	return `/*
---
id: ` + id + `
name: Retired
version: 1.0.0
adapter: voice
purpose: Test fixture.
author: Maker
published: "2026-01-01"
licence: MIT
permissions:
  helpers: [log]
voice:
  kind: ` + kind + `
  runtime: browser
  version: 1.0.0
` + voices + `  module: { sha256: ` + sum + `, size: 1 }
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 512 }
  sources:
    - id: main
      base_url: https://models.example.com/x/
      licence: MIT
      version: "1"
      files:
        - { path: m.bin, sha256: ` + sum + `, size: 1 }
---
*/
export default {};
`
}

// writeCache plants a fake downloaded model file in the old cache layout.
func writeCache(t *testing.T, root, plugin, version, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, plugin, version, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestMigrateVoicePlugins checks the whole consolidation for an existing
// user: the consolidated plugins are installed with their default instances,
// the retired plugins' caches move into the engine folders, and the voice
// choices and mirrors that named a retired plugin are cleared.
func TestMigrateVoicePlugins(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, db := newMigrationFixture(t)

	// An existing user with two retired plugins installed, choices saved and
	// models downloaded.
	for _, m := range []struct{ id, kind string }{{"tts-kokoro", "tts"}, {"stt-moonshine", "stt"}} {
		if _, err := st.InstallBuiltInFiles(ctx, retiredSource(m.id, m.kind), nil); err != nil {
			t.Fatalf("install retired plugin: %v", err)
		}
	}
	if err := prefs.Save(ctx, voice.Prefs{TTSPlugin: "tts-kokoro", TTSVoice: "af_heart", STTPlugin: "stt-moonshine", Speed: 1,
		Overrides: map[string]string{"tts-kokoro/model": "https://mirror.example.com/k/"}}); err != nil {
		t.Fatal(err)
	}
	// Plant a legacy bare key the way a pre-consolidation install stored it;
	// the shape check refuses it now, so it goes in around the store.
	if _, err := db.ExecContext(ctx, `UPDATE voice_prefs SET overrides_json = ? WHERE id = 1`,
		`{"tts-kokoro/model":"https://mirror.example.com/k/","main":"https://mirror.example.com/m/"}`); err != nil {
		t.Fatal(err)
	}
	old1 := writeCache(t, root, "tts-kokoro", "1.0.0", "onnx/model.onnx", "kokoro-model")
	old2 := writeCache(t, root, "stt-moonshine", "1.0.0", "onnx/encoder.onnx", "moonshine-model")

	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// The consolidated plugins are installed with their seeded instances and
	// the engine setting chosen.
	for _, id := range []string{"tts-local", "stt-local"} {
		if _, err := st.Latest(ctx, id); err != nil {
			t.Errorf("%s not installed: %v", id, err)
		}
	}
	if inst, err := st.GetInstance(ctx, "tts-local"); err != nil || inst.Settings["engine"] != "kokoro" {
		t.Errorf("tts seed: %+v, %v", inst, err)
	}
	if inst, err := st.GetInstance(ctx, "stt-local"); err != nil || inst.Settings["engine"] != "moonshine" {
		t.Errorf("stt seed: %+v, %v", inst, err)
	}
	// A kind the user did not have is not installed.
	if _, err := st.Latest(ctx, "stt-whisper"); err == nil {
		t.Error("an uninstalled retired plugin came back")
	}

	// The caches moved into the engine folders, contents intact, and the
	// retired folders are gone.
	for old := range map[string]string{old1: "kokoro-model", old2: "moonshine-model"} {
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Errorf("old cache file still at %s", old)
		}
	}
	for p, want := range map[string]string{
		filepath.Join(root, "tts-local", "kokoro", "1.0.0", "onnx", "model.onnx"):      "kokoro-model",
		filepath.Join(root, "stt-local", "moonshine", "1.0.0", "onnx", "encoder.onnx"): "moonshine-model",
	} {
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Errorf("moved cache %s: %q, %v", p, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "tts-kokoro")); !os.IsNotExist(err) {
		t.Error("retired cache folder still exists")
	}

	// The choices and the mirrors that named a retired plugin are cleared.
	got, err := prefs.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.TTSPlugin != "" || got.TTSVoice != "" || got.STTPlugin != "" {
		t.Errorf("choices not cleared: %+v", got)
	}
	if len(got.Overrides) != 0 {
		t.Errorf("mirrors not cleared: %+v", got.Overrides)
	}

	// The retired plugins are removed by the startup removal, and a second
	// migration run does nothing.
	if err := removeRetiredPlugins(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tts-kokoro", "stt-moonshine"} {
		if _, err := st.Latest(ctx, id); err == nil {
			t.Errorf("retired plugin %s still installed", id)
		}
	}
	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if _, err := st.Latest(ctx, "tts-local"); err != nil {
		t.Error("second run removed the consolidated plugin")
	}
}

// TestMigrateVoicePluginsKeepsExistingTarget checks the cache move when the
// user already downloaded through the consolidated plugin: existing target
// files are kept and only missing ones move.
func TestMigrateVoicePluginsKeepsExistingTarget(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, _ := newMigrationFixture(t)
	if _, err := st.InstallBuiltInFiles(ctx, retiredSource("tts-heart", "tts"), nil); err != nil {
		t.Fatal(err)
	}
	writeCache(t, root, "tts-heart", "1.0.0", "models/v2g.pdn", "old-voice")
	writeCache(t, root, "tts-heart", "1.0.0", "models/v2f.pdn", "old-voice-hq")
	// The user already downloaded the fast voice through the new plugin.
	writeCache(t, root, "tts-local/heart", "1.0.0", "models/v2g.pdn", "new-voice")

	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	dir := filepath.Join(root, "tts-local", "heart", "1.0.0", "models")
	if b, _ := os.ReadFile(filepath.Join(dir, "v2g.pdn")); string(b) != "new-voice" {
		t.Errorf("existing target file overwritten: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "v2f.pdn")); string(b) != "old-voice-hq" {
		t.Errorf("missing file not moved: %q", b)
	}
}

// TestMigrateVoicePluginsNoop checks that an install without any retired
// plugin is left untouched.
func TestMigrateVoicePluginsNoop(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, _ := newMigrationFixture(t)
	if err := prefs.Save(ctx, voice.Prefs{TTSPlugin: "", Speed: 1.5}); err != nil {
		t.Fatal(err)
	}
	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := st.Latest(ctx, "tts-local"); err == nil {
		t.Error("consolidated plugin installed without a retired plugin")
	}
	if got, _ := prefs.Get(ctx); got.Speed != 1.5 {
		t.Errorf("preferences touched: %+v", got)
	}
}

// TestMigrateVoicePluginsMovesOrphanCaches checks that a retired plugin's
// cache is moved even when the plugin itself is no longer installed: no route
// could remove those files afterwards.
func TestMigrateVoicePluginsMovesOrphanCaches(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, _ := newMigrationFixture(t)
	old := writeCache(t, root, "tts-kokoro", "1.0.0", "onnx/model.onnx", "kokoro-model")
	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old cache file still in place: %v", err)
	}
	moved := filepath.Join(root, "tts-local", "kokoro", "1.0.0", "onnx", "model.onnx")
	if b, err := os.ReadFile(moved); err != nil || string(b) != "kokoro-model" {
		t.Errorf("orphan cache not moved: %v %q", err, b)
	}
	// No retired plugin was installed, so nothing is installed either.
	if _, err := st.Latest(ctx, "tts-local"); err == nil {
		t.Error("consolidated plugin installed without a retired plugin")
	}
}

// TestMigrateVoicePluginsTurnsOffVoiceMode checks that retiring the
// recognition plugin turns voice mode off instead of leaving a microphone
// that cannot work.
func TestMigrateVoicePluginsTurnsOffVoiceMode(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, _ := newMigrationFixture(t)
	if _, err := st.InstallBuiltInFiles(ctx, retiredSource("stt-moonshine", "stt"), nil); err != nil {
		t.Fatal(err)
	}
	if err := prefs.Save(ctx, voice.Prefs{STTPlugin: "stt-moonshine", Enabled: true, Speed: 1}); err != nil {
		t.Fatal(err)
	}
	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	got, err := prefs.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.STTPlugin != "" || got.Enabled {
		t.Errorf("voice mode left on without a recognition plugin: %+v", got)
	}
}

// TestMigrateVoicePluginsErrorReturned checks that a filesystem failure in the
// cache move is returned, so the caller can degrade (keep the old plugins and
// retry next start) instead of bricking startup.
func TestMigrateVoicePluginsErrorReturned(t *testing.T) {
	ctx := context.Background()
	st, cat, prefs, root, _ := newMigrationFixture(t)
	if _, err := st.InstallBuiltInFiles(ctx, retiredSource("tts-kokoro", "tts"), nil); err != nil {
		t.Fatal(err)
	}
	// A file where the cache root directory should be makes the move fail.
	if err := os.WriteFile(root, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := migrateVoicePlugins(ctx, st, cat, prefs, root); err == nil {
		t.Fatal("migration succeeded despite the broken cache root")
	}
}
