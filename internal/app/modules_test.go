// This file tests that the voice module source serves the modules of the
// version that is actually installed: the bundled copy's modules while the
// bundled version is installed, and the stored package files after a registry
// upgrade moved the plugin to a newer version.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/skills"
	"falco/internal/storage"
)

// registryVoiceSource builds a minimal multi-engine voice plugin with the
// given id and version, pinning newModule as the module of every engine.
func registryVoiceSource(id, version string, newModule []byte) string {
	sum := sha256.Sum256(newModule)
	hash := hex.EncodeToString(sum[:])
	engine := func(eid string) string {
		return fmt.Sprintf(`    - id: %s
      label: Engine %s
      detail: Fast, small download
      version: 1.0.0
      voices:
        - { id: one, label: One, gender: female, language: en-US }
      module: { sha256: %s, size: %d }
      sources:
        - id: main
          base_url: https://models.example.com/repo/
          licence: Apache-2.0
          version: "1"
          files:
            - { path: model.onnx, sha256: %s, size: 1000 }
`, eid, eid, hash, len(newModule), hash)
	}
	return fmt.Sprintf(`/*
---
id: %s
name: Test voice
version: %s
author: Test Author
published: "2026-01-01"
adapter: voice
purpose: Speak.
permissions:
  helpers: [log]
settings:
  - name: engine
    label: Engine
    type: enum
    options: [kokoro, heart]
voice:
  kind: tts
  runtime: browser
  engine_setting: engine
  engines:
%s%s---
*/
export function speak() {}
`, id, version, engine("kokoro"), engine("heart"))
}

// TestModuleSourceServesInstalledVersion checks the module source across a
// registry upgrade of a bundled voice plugin.
func TestModuleSourceServesInstalledVersion(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/falco.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, skills.New(db))
	catalog, err := bundled.NewCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	src := moduleSource{official: catalog, store: store}

	// Install the bundled tts-local: its modules come from the binary.
	if err := catalog.Install(ctx, "tts-local"); err != nil {
		t.Fatal(err)
	}
	wantBundled, ok := catalog.VoiceModule("tts-local", "kokoro")
	if !ok {
		t.Fatal("catalog has no kokoro module")
	}
	got, ok := src.VoiceModule("tts-local", "kokoro")
	if !ok || string(got) != string(wantBundled) {
		t.Fatal("bundled install did not serve the catalog module")
	}

	// Upgrade it from the registry to a newer version with different modules.
	newModule := []byte("// registry module v2\n")
	p, err := store.InstallRegistry(ctx, plugins.ThirdPartyInput{
		Source: registryVoiceSource("tts-local", "9.9.9", newModule),
		Files: map[string][]byte{
			"module-kokoro.js": newModule,
			"module-heart.js":  newModule,
		},
	})
	if err != nil {
		t.Fatalf("registry upgrade refused: %v", err)
	}
	if p.Version != "9.9.9" {
		t.Fatalf("installed version = %s", p.Version)
	}

	// The source must now serve the stored modules of 9.9.9, not the bundled
	// ones: the catalog still holds the old bytes and would fail the pin check.
	got, ok = src.VoiceModule("tts-local", "kokoro")
	if !ok || string(got) != string(newModule) {
		t.Fatal("upgraded install did not serve its stored module")
	}
	got, ok = src.VoiceModule("tts-local", "heart")
	if !ok || string(got) != string(newModule) {
		t.Fatal("upgraded install did not serve the heart engine module")
	}

	// A plugin the catalog does not know serves its stored files as before.
	userModule := []byte("// user module\n")
	if _, err := store.InstallThirdParty(ctx, plugins.ThirdPartyInput{
		Source: registryVoiceSource("user-voice", "1.0.0", userModule),
		Files: map[string][]byte{
			"module-kokoro.js": userModule,
			"module-heart.js":  userModule,
		},
	}); err != nil {
		t.Fatalf("user install refused: %v", err)
	}
	got, ok = src.VoiceModule("user-voice", "kokoro")
	if !ok || string(got) != string(userModule) {
		t.Fatal("user plugin did not serve its stored module")
	}
}
