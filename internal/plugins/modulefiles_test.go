// This file tests that an install refuses a voice plugin whose pinned
// browser modules are missing from its files or do not match their pins,
// so a reviewed package can never be stored without the modules it declares.
package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"falco/internal/skills"
	"falco/internal/storage"
)

// voiceModuleBytes is the stand-in browser module of the test voice plugin.
var voiceModuleBytes = []byte("// engine module\n")

// voicePluginSource builds a minimal valid multi-engine voice plugin at the
// given version, pinning voiceModuleBytes as the module of engine "first".
func voicePluginSource(version string) string {
	sum := sha256.Sum256(voiceModuleBytes)
	hash := hex.EncodeToString(sum[:])
	return fmt.Sprintf(`/*
---
id: test-voice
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
    options: [first]
voice:
  kind: tts
  runtime: browser
  engine_setting: engine
  engines:
    - id: first
      label: First engine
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
---
*/
export function speak() {}
`, version, hash, len(voiceModuleBytes), hash)
}

// newModuleTestStore opens a fresh store for the module file tests.
func newModuleTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/falco.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewStore(db, nil, skills.New(db))
}

// TestInstallRefusesMissingOrMismatchedModules checks the install gate for
// user and registry installs: a declared engine module must be present and
// match its pin, and a correct package installs with its module stored.
func TestInstallRefusesMissingOrMismatchedModules(t *testing.T) {
	ctx := context.Background()

	// A user install without the module file is refused.
	s := newModuleTestStore(t)
	_, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: voicePluginSource("1.0.0")})
	if err == nil || !strings.Contains(err.Error(), "module-first.js is missing") {
		t.Fatalf("missing module: expected refusal, got %v", err)
	}

	// A registry install with a module that does not match its pin is refused.
	s = newModuleTestStore(t)
	wrong := []byte("// tampered module\n")
	_, err = s.InstallRegistry(ctx, ThirdPartyInput{
		Source: voicePluginSource("1.0.0"),
		Files:  map[string][]byte{"module-first.js": wrong},
	})
	if err == nil || !strings.Contains(err.Error(), "does not match its pinned hash") {
		t.Fatalf("mismatched module: expected refusal, got %v", err)
	}

	// The same package with the pinned module installs and stores the file.
	s = newModuleTestStore(t)
	p, err := s.InstallRegistry(ctx, ThirdPartyInput{
		Source: voicePluginSource("1.0.0"),
		Files:  map[string][]byte{"module-first.js": voiceModuleBytes},
	})
	if err != nil {
		t.Fatalf("correct package refused: %v", err)
	}
	b, ok, err := s.FileOf(ctx, p.ID, p.Version, "module-first.js")
	if err != nil || !ok || string(b) != string(voiceModuleBytes) {
		t.Fatalf("stored module = %q, %v, %v", b, ok, err)
	}
}

// TestInstallBundledNeedsNoModuleFiles checks that a bundled install, whose
// modules ship in the binary and are served from the catalog, still passes
// without any module files.
func TestInstallBundledNeedsNoModuleFiles(t *testing.T) {
	ctx := context.Background()
	s := newModuleTestStore(t)
	if _, err := s.InstallBuiltIn(ctx, voicePluginSource("1.0.0")); err != nil {
		t.Fatalf("bundled install without module files refused: %v", err)
	}
}
