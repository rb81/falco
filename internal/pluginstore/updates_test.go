// Tests for the hybrid update check: it installs newer listed versions of
// installed plugins after review, does nothing while the store is off, skips
// blocked reviews, and returns listing failures to the caller.
package pluginstore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"falco/internal/httpegress"
	"falco/internal/plugins"
)

// updateSource is a minimal valid plugin at the given version, with the author
// line omitted when blocked is set so the review blocks it.
func updateSource(version string, blocked bool) string {
	author := "author: Test Author\n"
	if blocked {
		author = ""
	}
	return `/*
---
id: up-one
name: Up One
version: ` + version + `
` + author + `published: "2026-01-01"
adapter: calendar
purpose: A test plugin.
permissions:
  helpers: [log]
---
*/
export function list_events() { return []; }
`
}

// updateZip packs one plugin.js source into a zip.
func updateZip(t *testing.T, source string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(source)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// updateFixture wires a store with an active subscription, a plugin store
// holding up-one at oldVersion, and a fake transport serving the given listing
// and zip.
func updateFixture(t *testing.T, oldVersion string, listing *Index, zipData []byte) (*Store, *plugins.Store, *fakeStreamDoer, *Client) {
	t.Helper()
	ctx := context.Background()
	s := testStore(t)
	if err := s.AcceptTerms(ctx, CurrentTermsVersion); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	ps := plugins.NewStore(s.db, nil, nil)
	if _, err := ps.InstallBuiltIn(ctx, updateSource(oldVersion, false)); err != nil {
		t.Fatal(err)
	}
	indexData, err := Marshal(listing)
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeStreamDoer{
		fakeDoer: fakeDoer{responses: []*httpegress.Response{okResponse(string(indexData), "e1")}},
		streams:  []*httpegress.StreamResponse{streamResponse(zipData)},
	}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	return s, ps, d, c
}

// listingFor builds a one-plugin listing whose entry describes zipData.
func listingFor(t *testing.T, version string, zipData []byte) *Index {
	t.Helper()
	sum := sha256.Sum256(zipData)
	return &Index{Plugins: []IndexPlugin{{
		ID: "up-one", Name: "Up One", Adapter: "calendar", Latest: version,
		Versions: []IndexVersion{{
			Version: version, ZipSHA256: hex.EncodeToString(sum[:]), Size: len(zipData),
			URL: "plugins/up-one/versions/" + version + "/plugin.zip",
		}},
	}}}
}

// TestCheckUpdatesInstallsNewer covers the happy path: a newer listed version
// of an installed plugin is downloaded, reviewed and installed as official.
func TestCheckUpdatesInstallsNewer(t *testing.T) {
	ctx := context.Background()
	zipData := updateZip(t, updateSource("2.0.0", false))
	s, ps, d, c := updateFixture(t, "1.0.0", listingFor(t, "2.0.0", zipData), zipData)

	results, err := c.CheckUpdates(ctx, s, ps, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Skipped != "" || results[0].From != "1.0.0" || results[0].To != "2.0.0" {
		t.Fatalf("results: %+v", results)
	}
	latest, err := ps.Latest(ctx, "up-one")
	if err != nil || latest.Version != "2.0.0" || !latest.BuiltIn {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
	if len(d.requests) == 0 {
		t.Fatalf("no requests made")
	}
}

// TestCheckUpdatesOffDoesNothing checks the store-off skip.
func TestCheckUpdatesOffDoesNothing(t *testing.T) {
	ctx := context.Background()
	s := testStore(t) // never enabled
	ps := plugins.NewStore(s.db, nil, nil)
	if _, err := ps.InstallBuiltIn(ctx, updateSource("1.0.0", false)); err != nil {
		t.Fatal(err)
	}
	d := &fakeStreamDoer{}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	results, err := c.CheckUpdates(ctx, s, ps, nil, nil)
	if err != nil || results != nil {
		t.Fatalf("off store: results=%v err=%v", results, err)
	}
	if len(d.requests) != 0 {
		t.Fatalf("off store made requests: %v", d.requests)
	}
}

// TestCheckUpdatesSkipsBlocked checks that a blocked review skips the plugin
// and leaves the installed version alone.
func TestCheckUpdatesSkipsBlocked(t *testing.T) {
	ctx := context.Background()
	zipData := updateZip(t, updateSource("2.0.0", true)) // no author: blocked
	s, ps, _, c := updateFixture(t, "1.0.0", listingFor(t, "2.0.0", zipData), zipData)

	results, err := c.CheckUpdates(ctx, s, ps, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Skipped == "" {
		t.Fatalf("blocked update not skipped: %+v", results)
	}
	latest, err := ps.Latest(ctx, "up-one")
	if err != nil || latest.Version != "1.0.0" {
		t.Fatalf("blocked update changed the install: %+v, %v", latest, err)
	}
}

// TestCheckUpdatesListingFailure checks that a listing failure is returned.
func TestCheckUpdatesListingFailure(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.AcceptTerms(ctx, CurrentTermsVersion); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	ps := plugins.NewStore(s.db, nil, nil)
	if _, err := ps.InstallBuiltIn(ctx, updateSource("1.0.0", false)); err != nil {
		t.Fatal(err)
	}
	d := &fakeStreamDoer{fakeDoer: fakeDoer{errs: []error{errors.New("offline")}}}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	if _, err := c.CheckUpdates(ctx, s, ps, nil, nil); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("listing failure error = %v", err)
	}
}

// TestCheckUpdatesSkipsSkillChange checks that a newer listed version whose
// skill text differs waits for the owner's review: the skill text is seeded
// at install time, before any instance move, so an automatic install would
// replace the agent instructions silently. The same text installs as before.
func TestCheckUpdatesSkipsSkillChange(t *testing.T) {
	ctx := context.Background()
	withSkill := func(version, skill string) string {
		return strings.Replace(updateSource(version, false), "purpose: A test plugin.\n",
			"purpose: A test plugin.\nskill: "+skill+"\n", 1)
	}
	setup := func(t *testing.T, newSkill string) (*Store, *plugins.Store, *Client) {
		t.Helper()
		s := testStore(t)
		if err := s.AcceptTerms(ctx, CurrentTermsVersion); err != nil {
			t.Fatal(err)
		}
		if err := s.SetEnabled(ctx, true); err != nil {
			t.Fatal(err)
		}
		ps := plugins.NewStore(s.db, nil, nil)
		if _, err := ps.InstallBuiltIn(ctx, withSkill("1.0.0", "Keep notes.")); err != nil {
			t.Fatal(err)
		}
		zipData := updateZip(t, withSkill("2.0.0", newSkill))
		indexData, err := Marshal(listingFor(t, "2.0.0", zipData))
		if err != nil {
			t.Fatal(err)
		}
		d := &fakeStreamDoer{
			fakeDoer: fakeDoer{responses: []*httpegress.Response{okResponse(string(indexData), "e1")}},
			streams:  []*httpegress.StreamResponse{streamResponse(zipData)},
		}
		return s, ps, newClientWithDoer(d, func() time.Time { return time.Now() })
	}

	// A changed skill text skips the automatic install.
	s, ps, c := setup(t, "Different instructions.")
	results, err := c.CheckUpdates(ctx, s, ps, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !strings.Contains(results[0].Skipped, "skill text") {
		t.Fatalf("results: %+v", results)
	}
	if latest, err := ps.Latest(ctx, "up-one"); err != nil || latest.Version != "1.0.0" {
		t.Fatalf("skill-changed version installed anyway: %+v %v", latest, err)
	}

	// The same skill text still installs automatically.
	s, ps, c = setup(t, "Keep notes.")
	results, err = c.CheckUpdates(ctx, s, ps, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Skipped != "" {
		t.Fatalf("same-skill update skipped: %+v", results)
	}
	if latest, err := ps.Latest(ctx, "up-one"); err != nil || latest.Version != "2.0.0" {
		t.Fatalf("same-skill update not installed: %+v %v", latest, err)
	}
}
