// Tests for the origin each install path records: bundled plugins ship with
// Falco, registry plugins install from the official store, user plugins are
// added by the user. The settings page labels the source with it.
package plugins

import (
	"context"
	"path/filepath"
	"testing"

	"falco/internal/storage"
)

// originSource is a minimal valid plugin at the given id and version.
func originSource(id, version string) string {
	return `/*
---
id: ` + id + `
name: Origin Test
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

// TestInstallRecordsOrigin checks that each install path records where the
// plugin came from, that GetPlugin reads it back, and that reinstalling the
// same version through another path keeps the stored origin.
func TestInstallRecordsOrigin(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "origin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewStore(db, nil, nil)

	pb, err := s.InstallBuiltIn(ctx, originSource("plug-bundled", "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if pb.Origin != OriginBundled || !pb.BuiltIn {
		t.Fatalf("bundled install: origin %q built_in %v", pb.Origin, pb.BuiltIn)
	}
	pr, err := s.InstallRegistry(ctx, ThirdPartyInput{Source: originSource("plug-registry", "1.0.0")})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Origin != OriginRegistry || !pr.BuiltIn {
		t.Fatalf("registry install: origin %q built_in %v", pr.Origin, pr.BuiltIn)
	}
	pu, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: originSource("plug-user", "1.0.0")})
	if err != nil {
		t.Fatal(err)
	}
	if pu.Origin != OriginUser || pu.BuiltIn {
		t.Fatalf("user install: origin %q built_in %v", pu.Origin, pu.BuiltIn)
	}

	// GetPlugin reads the stored origin back.
	g, err := s.GetPlugin(ctx, "plug-registry", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if g.Origin != OriginRegistry {
		t.Fatalf("GetPlugin origin = %q", g.Origin)
	}

	// Reinstalling the same version through another path (startup sync over a
	// registry row of the same version) keeps the origin that is stored.
	pg, err := s.InstallBuiltIn(ctx, originSource("plug-registry", "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if pg.Origin != OriginRegistry {
		t.Fatalf("reinstall changed the stored origin to %q", pg.Origin)
	}
}
