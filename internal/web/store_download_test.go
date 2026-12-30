// This file tests the store download and install API: downloading a listed
// version reviews it and holds it under a token, installing stores it as an
// official plugin, and the guards (store off, unknown version, integrity
// failure) refuse before anything is kept.
package web

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"falco/internal/pluginpkg"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
)

// storePluginSource is a minimal valid plugin for download tests.
const storePluginSource = `/*
---
id: hello-calendar
name: Hello Calendar
version: 1.0.0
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

// testZip packs one plugin.js into a zip, like the registry build does.
func testZip(t *testing.T, source string) []byte {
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

// TestStoreDownloadAPI covers download, review, install and the guards.
func TestStoreDownloadAPI(t *testing.T) {
	s, _, listing, db, call := storeTestServer(t)
	// The download handlers need the plugin store and a staging area; the
	// helper wires only the state deps, so add them here.
	pluginStore := plugins.NewStore(db, nil, nil)
	s.d.Plugins = pluginStore
	s.registryStaging = pluginpkg.NewStaging(time.Minute, 4)
	zipData := testZip(t, storePluginSource)
	sum := sha256Hex(zipData)
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{
		ID: "hello-calendar", Name: "Hello Calendar", Adapter: "calendar", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", Digest: "x", ZipSHA256: sum, Size: len(zipData), URL: "plugins/hello-calendar/versions/1.0.0/plugin.zip"}},
	}}}
	listing.pkg = zipData

	// Download while the store is off is refused.
	if w := call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`); w.Code != http.StatusConflict {
		t.Fatalf("download while off: %d %s", w.Code, w.Body)
	}

	// Turn the store on through the API.
	w := call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}

	// Refresh runs the update check when the plugin store is wired.
	before := listing.checks
	if w := call("POST", "/api/store/refresh", `{}`); w.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	if listing.checks != before+1 {
		t.Fatalf("refresh did not run the update check: %d → %d", before, listing.checks)
	}

	// An unknown version is not in the listing.
	if w := call("POST", "/api/store/download", `{"id":"hello-calendar","version":"9.9.9"}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown version: %d %s", w.Code, w.Body)
	}

	// Download reviews the package and holds it under a token.
	w = call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}
	var out struct {
		Review pluginpkg.Review `json:"review"`
		Token  string           `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Review.Blocked || out.Token == "" {
		t.Fatalf("download review: blocked=%v token=%q %s", out.Review.Blocked, out.Token, w.Body)
	}
	if out.Review.ID != "hello-calendar" || out.Review.Author != "Test Author" {
		t.Fatalf("unexpected review: %+v", out.Review)
	}
	if len(listing.downloads) != 1 || listing.downloads[0] != "hello-calendar@1.0.0" {
		t.Fatalf("downloads: %v", listing.downloads)
	}

	// Install stores the plugin as official.
	w = call("POST", "/api/store/install/"+out.Token, `{}`)
	if w.Code != http.StatusOK {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	p, err := pluginStore.Latest(t.Context(), "hello-calendar")
	if err != nil {
		t.Fatal(err)
	}
	if !p.BuiltIn || p.Version != "1.0.0" {
		t.Fatalf("installed plugin: built_in=%v version=%s", p.BuiltIn, p.Version)
	}
	if p.Origin != plugins.OriginRegistry {
		t.Fatalf("installed plugin origin = %q, want registry", p.Origin)
	}

	// The token is single-use.
	if w := call("POST", "/api/store/install/"+out.Token, `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("reused token: %d %s", w.Code, w.Body)
	}

	// An integrity failure refuses the download before anything is kept.
	listing.pkgErr = pluginstore.ErrIntegrity
	w = call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("integrity failure: %d %s", w.Code, w.Body)
	}
	if !errors.Is(listing.pkgErr, pluginstore.ErrIntegrity) {
		t.Fatal("test setup lost the integrity error")
	}
}

// sha256Hex returns the hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TestStoreDownloadBlocked answers a blocked review without a token.
func TestStoreDownloadBlocked(t *testing.T) {
	s, _, listing, db, call := storeTestServer(t)
	s.d.Plugins = plugins.NewStore(db, nil, nil)
	s.registryStaging = pluginpkg.NewStaging(time.Minute, 4)
	// A plugin with no author is blocked by the review.
	bad := strings.Replace(storePluginSource, "author: Test Author\n", "", 1)
	zipData := testZip(t, bad)
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{
		ID: "hello-calendar", Name: "Hello", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", ZipSHA256: sha256Hex(zipData), Size: len(zipData), URL: "x"}},
	}}}
	listing.pkg = zipData
	if w := call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`); w.Code != http.StatusOK {
		t.Fatalf("enable: %d", w.Code)
	}
	w := call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}
	var out struct {
		Review pluginpkg.Review `json:"review"`
		Token  string           `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Review.Blocked || out.Token != "" {
		t.Fatalf("blocked review should carry no token: %+v", out)
	}
}

// TestStoreUninstallPurge checks the uninstall-keeps / delete-purges split:
// a plain uninstall removes the plugin but keeps the cached package, and a
// purge also deletes the cache. The plugin list flags cached packages.
func TestStoreUninstallPurge(t *testing.T) {
	ctx := t.Context()
	s, store, listing, db, call := storeTestServer(t)
	pluginStore := plugins.NewStore(db, nil, nil)
	s.d.Plugins = pluginStore
	s.registryStaging = pluginpkg.NewStaging(time.Minute, 4)
	zipData := testZip(t, storePluginSource)
	sum := sha256Hex(zipData)
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{
		ID: "hello-calendar", Name: "Hello Calendar", Adapter: "calendar", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", ZipSHA256: sum, Size: len(zipData), URL: "plugins/hello-calendar/versions/1.0.0/plugin.zip"}},
	}}}
	listing.pkg = zipData
	if w := call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`); w.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	w := call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`)
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("download: %s %v", w.Body, err)
	}
	if w := call("POST", "/api/store/install/"+out.Token, `{}`); w.Code != http.StatusOK {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	// The fake download does not cache, so cache the package directly.
	if err := store.PutCachedPackage(ctx, "hello-calendar", "1.0.0", zipData, sum); err != nil {
		t.Fatal(err)
	}

	// The plugin list flags the cached package.
	w = call("GET", "/api/plugins", "")
	var pl struct {
		Plugins []struct {
			ID           string `json:"id"`
			Origin       string `json:"origin"`
			StorePackage bool   `json:"store_package"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pl); err != nil {
		t.Fatal(err)
	}
	var flagged bool
	for _, p := range pl.Plugins {
		if p.ID == "hello-calendar" && p.StorePackage {
			flagged = true
		}
		if p.ID == "hello-calendar" && p.Origin != "registry" {
			t.Errorf("plugin list origin = %q, want registry", p.Origin)
		}
	}
	if !flagged {
		t.Fatalf("store_package not flagged: %s", w.Body)
	}

	// A plain uninstall removes the plugin but keeps the cached package.
	if w := call("DELETE", "/api/plugins/hello-calendar", ""); w.Code != http.StatusNoContent {
		t.Fatalf("uninstall: %d %s", w.Code, w.Body)
	}
	if _, err := pluginStore.Latest(ctx, "hello-calendar"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("plugin still installed: %v", err)
	}
	if _, _, ok, err := store.CachedPackage(ctx, "hello-calendar", "1.0.0"); err != nil || !ok {
		t.Fatalf("uninstall purged the package cache: ok=%v err=%v", ok, err)
	}

	// Reinstall, then a purge removes the plugin and the cached package.
	if _, err := pluginStore.InstallRegistry(ctx, plugins.ThirdPartyInput{Source: storePluginSource}); err != nil {
		t.Fatal(err)
	}
	if w := call("DELETE", "/api/plugins/hello-calendar?purge=1", ""); w.Code != http.StatusNoContent {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	if _, err := pluginStore.Latest(ctx, "hello-calendar"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("plugin still installed after purge: %v", err)
	}
	if _, _, ok, err := store.CachedPackage(ctx, "hello-calendar", "1.0.0"); err != nil || ok {
		t.Fatalf("purge kept the package cache: ok=%v err=%v", ok, err)
	}
	_ = s
	_ = listing
}

// TestStoreInstallRequiresActive checks the terms gate at install time: a
// token issued while the store was active stops being installable when the
// store is turned off, and works again once it is re-enabled within the
// token's lifetime.
func TestStoreInstallRequiresActive(t *testing.T) {
	s, _, listing, db, call := storeTestServer(t)
	pluginStore := plugins.NewStore(db, nil, nil)
	s.d.Plugins = pluginStore
	s.registryStaging = pluginpkg.NewStaging(time.Minute, 4)
	zipData := testZip(t, storePluginSource)
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{
		ID: "hello-calendar", Name: "Hello Calendar", Adapter: "calendar", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", ZipSHA256: sha256Hex(zipData), Size: len(zipData), URL: "plugins/hello-calendar/versions/1.0.0/plugin.zip"}},
	}}}
	listing.pkg = zipData

	enable := func() {
		t.Helper()
		if w := call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`); w.Code != http.StatusOK {
			t.Fatalf("enable: %d %s", w.Code, w.Body)
		}
	}
	enable()
	w := call("POST", "/api/store/download", `{"id":"hello-calendar","version":"1.0.0"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Token == "" {
		t.Fatal("no token issued")
	}

	// Turn the store off: the outstanding token no longer installs.
	if w := call("POST", "/api/store/disable", `{}`); w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if w := call("POST", "/api/store/install/"+out.Token, `{}`); w.Code != http.StatusConflict {
		t.Fatalf("install while off: %d %s", w.Code, w.Body)
	}
	if _, err := pluginStore.Latest(t.Context(), "hello-calendar"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("plugin installed while store off: %v", err)
	}

	// Re-enable within the token's lifetime: the same token installs now.
	enable()
	if w := call("POST", "/api/store/install/"+out.Token, `{}`); w.Code != http.StatusOK {
		t.Fatalf("install after re-enable: %d %s", w.Code, w.Body)
	}
	if p, err := pluginStore.Latest(t.Context(), "hello-calendar"); err != nil || p.Version != "1.0.0" {
		t.Fatalf("plugin not installed after re-enable: %+v %v", p, err)
	}
}
