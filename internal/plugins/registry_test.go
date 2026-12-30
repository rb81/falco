// Tests for installing plugins from the official registry: they are stored
// as official, can upgrade a bundled install of the same id, can never
// replace a user-added plugin, and refuse to move an install backwards.
package plugins

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/storage"
)

// registrySource is a minimal valid plugin at the given version.
func registrySource(version string) string {
	return `/*
---
id: hello-calendar
name: Hello Calendar
version: ` + version + `
author: Test Author
published: "2026-01-01"
adapter: calendar
purpose: A test plugin.
permissions:
  helpers: [log]
---
*/
export function list_events() { return []; }
`
}

// TestInstallRegistry covers the origin and version rules of registry installs.
func TestInstallRegistry(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewStore(db, nil, nil)

	// A fresh registry install is stored as official.
	p, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: registrySource("1.0.0")})
	if err != nil {
		t.Fatal(err)
	}
	if !p.BuiltIn {
		t.Fatalf("registry plugin not stored as official")
	}

	// A newer registry version upgrades the official install.
	p2, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: registrySource("1.1.0")})
	if err != nil {
		t.Fatalf("registry upgrade: %v", err)
	}
	if p2.Version != "1.1.0" {
		t.Fatalf("upgrade version = %s", p2.Version)
	}

	// Moving backwards is refused.
	if _, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: registrySource("1.0.5")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("older version error = %v, want ErrConflict", err)
	}

	// The same version with different code is refused by the digest rule.
	changed := strings.Replace(registrySource("1.1.0"), "A test plugin.", "Changed purpose.", 1)
	if _, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: changed}); !errors.Is(err, ErrConflict) {
		t.Fatalf("same version different code error = %v, want ErrConflict", err)
	}

	// A registry plugin can never replace a user-added one with the same id.
	s2 := NewStore(db, nil, nil)
	if _, err := s2.InstallThirdParty(ctx, ThirdPartyInput{Source: strings.Replace(registrySource("1.0.0"), "id: hello-calendar", "id: other-plugin", 1)}); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(registrySource("2.0.0"), "id: hello-calendar", "id: other-plugin", 1)
	if _, err := s2.InstallRegistry(ctx, ThirdPartyInput{Source: other}); !errors.Is(err, ErrConflict) {
		t.Fatalf("registry over third-party error = %v, want ErrConflict", err)
	}

	// And a user-added zip can never take a registry plugin's id.
	if _, err := s2.InstallThirdParty(ctx, ThirdPartyInput{Source: registrySource("3.0.0")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("third-party over registry error = %v, want ErrConflict", err)
	}
}

// TestInstallRegistryUpgradesBundled checks that a registry version can move
// a bundled install of the same id forward, which is the hybrid update path.
func TestInstallRegistryUpgradesBundled(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "hybrid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewStore(db, nil, nil)
	if _, err := s.InstallBuiltIn(ctx, registrySource("1.0.0")); err != nil {
		t.Fatal(err)
	}
	p, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: registrySource("1.1.0")})
	if err != nil {
		t.Fatalf("registry over bundled: %v", err)
	}
	if !p.BuiltIn || p.Version != "1.1.0" {
		t.Fatalf("hybrid install: built_in=%v version=%s", p.BuiltIn, p.Version)
	}
	// Both versions stay installed, and the latest is the registry one.
	latest, err := s.Latest(ctx, "hello-calendar")
	if err != nil || latest.Version != "1.1.0" {
		t.Fatalf("latest = %v, %v", latest, err)
	}
	if _, err := s.GetPlugin(ctx, "hello-calendar", "1.0.0"); err != nil {
		t.Fatalf("bundled version was removed: %v", err)
	}
}

// TestInstallRefusedRetiredID checks that a retired plugin id is refused on
// every install path, so an upload or registry download reusing one cannot be
// silently uninstalled with all its data at the next start.
func TestInstallRefusedRetiredID(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	store.Refuse("old-plugin")
	src := strings.Replace(registrySource("1.0.0"), "id: hello-calendar", "id: old-plugin", 1)
	installs := map[string]func() error{
		"third party": func() error { _, err := store.InstallThirdParty(ctx, ThirdPartyInput{Source: src}); return err },
		"registry":    func() error { _, err := store.InstallRegistry(ctx, ThirdPartyInput{Source: src}); return err },
		"built in":    func() error { _, err := store.InstallBuiltIn(ctx, src); return err },
	}
	for name, install := range installs {
		if err := install(); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: got %v, want ErrConflict", name, err)
		}
	}
	// A plugin id that is not retired still installs.
	if _, err := store.InstallBuiltIn(ctx, registrySource("1.0.0")); err != nil {
		t.Fatalf("normal install refused: %v", err)
	}
}
