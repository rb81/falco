// These tests cover the bundled plugin catalog: protected plugins and seeds
// are installed at startup, optional plugins only when the user installs them,
// and an uninstalled plugin is not brought back by a later sync.
package bundled

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

func newCatalog(t *testing.T) (*Catalog, *plugins.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	st := plugins.NewStore(db, sec, skills.New(db))
	cat, err := NewCatalog(st)
	if err != nil {
		t.Fatal(err)
	}
	return cat, st
}

func TestCatalogSyncInstallUninstall(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	if _, err := st.GetInstance(ctx, "exa"); err != nil {
		t.Fatalf("seeded instance missing: %v", err)
	}
	if inst, _ := st.GetInstance(ctx, "exa"); inst.Deletable {
		t.Fatal("seeded instance must not be deletable")
	}
	if len(cat.RecommendedTools("exa")) == 0 {
		t.Fatal("seed should recommend tools")
	}
	if got, _ := st.ListPlugins(ctx, "calendar"); len(got) != 0 {
		t.Fatalf("optional plugin installed without request: %+v", got)
	}
	offers, err := cat.Offers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var offered bool
	for _, o := range offers {
		if o.ID == "caldav" && !o.Installed && !o.Protected {
			offered = true
		}
	}
	if !offered {
		t.Fatalf("caldav should be offered: %+v", offers)
	}
	var filesOffer *Offer
	for i := range offers {
		if offers[i].Adapter == "files" {
			filesOffer = &offers[i]
			break
		}
	}
	if filesOffer == nil || filesOffer.Installed || filesOffer.Protected {
		t.Fatalf("files plugin should be optional and offered: %+v", filesOffer)
	}
	if err := cat.Install(ctx, filesOffer.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.Uninstall(ctx, filesOffer.ID); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ListPlugins(ctx, "files"); len(got) != 0 {
		t.Fatalf("uninstalled files plugin came back: %+v", got)
	}
	if err := cat.Install(ctx, "caldav"); err != nil {
		t.Fatal(err)
	}
	if err := st.Uninstall(ctx, "caldav"); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ListPlugins(ctx, "calendar"); len(got) != 0 {
		t.Fatalf("uninstalled plugin came back: %+v", got)
	}
	if err := st.Uninstall(ctx, "mcp"); err == nil {
		t.Fatal("protected plugin must not uninstall")
	}
}

// TestVoicePluginsAreValidAndModulesMatchPins checks that each bundled voice
// plugin parses and that its embedded browser module matches the hash and size
// pinned in its metadata. If this fails after editing a module, update the
// module pin in the plugin's metadata (see docs/voice-plugins.md).
func TestVoicePluginsAreValidAndModulesMatchPins(t *testing.T) {
	cat, _ := newCatalog(t)
	kinds := map[string]bool{}
	for i, m := range cat.metas {
		if m.Voice == nil {
			continue
		}
		kinds[m.Voice.Kind] = true
		if m.Voice.Runtime == "remote" {
			if _, has := cat.VoiceModule(m.ID, ""); has {
				t.Errorf("%s: a remote plugin has no browser module", m.ID)
			}
			continue
		}
		b, ok := cat.VoiceModule(m.ID, "")
		sum := sha256.Sum256(b)
		if !ok || int64(len(b)) != m.Voice.Module.Size || hex.EncodeToString(sum[:]) != m.Voice.Module.SHA256 {
			t.Errorf("%s: module does not match its pin", m.ID)
		}
		if cat.entries[i].Protected {
			t.Errorf("%s: voice plugins are optional and must not be installed at start", m.ID)
		}
	}
	if !kinds["tts"] || !kinds["stt"] {
		t.Fatalf("expected a tts and an stt voice plugin, got %v", kinds)
	}
	if _, ok := cat.VoiceModule("smtp", ""); ok {
		t.Fatal("a plugin without a module must have none")
	}
}

// TestSFTPFilesSchemaHasNoHostKeyInput checks that the owner cannot type a
// host-key fingerprint. The pin is saved only when the owner approves a server
// key read from the server, so the settings validator must refuse a typed one.
func TestSFTPFilesSchemaHasNoHostKeyInput(t *testing.T) {
	cat, _ := newCatalog(t)
	var sftp *pluginmeta.Metadata
	for _, m := range cat.metas {
		if m.Backend == "sftp" {
			sftp = m
		}
	}
	if sftp == nil {
		t.Fatal("sftp files plugin is missing")
	}
	for _, s := range sftp.Settings {
		if s.Name == "host_key_sha256" {
			t.Fatal("sftp schema offers a typed host-key input")
		}
	}
	values := map[string]any{
		"host": "files.example.com", "port": 22, "root": "/srv/account",
		"username": "falco", "password": "test-secret",
	}
	if err := sftp.ValidateSettings(values); err != nil {
		t.Fatalf("valid SFTP settings rejected: %v", err)
	}
	values["host_key_sha256"] = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := sftp.ValidateSettings(values); err == nil {
		t.Fatal("a typed host-key fingerprint passed settings validation")
	}
}

// TestBundledPluginsNameTheirAuthor checks that every shipped plugin says who
// made it and links to the author.
func TestBundledPluginsNameTheirAuthor(t *testing.T) {
	cat, _ := newCatalog(t)
	for _, m := range cat.metas {
		if m.Author != "Rakan Brahedni" || m.AuthorURL != "https://github.com/rb81" {
			t.Errorf("%s: author %q, url %q", m.ID, m.Author, m.AuthorURL)
		}
	}
}

// TestCatalogSyncUpgradesChangedBundledPlugin reproduces the startup conflict
// that a bundled content change without a version bump caused: an older
// bundled version with a different digest is already installed. Sync must
// install the new bundled version and move the instances to it, not fail.
func TestCatalogSyncUpgradesChangedBundledPlugin(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	idx := -1
	for i, m := range cat.metas {
		if m.ID == "mcp" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("mcp entry missing from the catalog")
	}
	e, m := cat.entries[idx], cat.metas[idx]
	// Install an older version of the same plugin with different content, as
	// an existing installation would have after the bundled file changed.
	old := strings.Replace(e.Source, "version: "+m.Version, "version: 0.9.0", 1)
	if old == e.Source {
		t.Fatal("version line not found in the bundled source")
	}
	oldPlugin, err := st.InstallBuiltInFiles(ctx, old, e.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "mcp-old", PluginID: oldPlugin.ID, PluginVersion: oldPlugin.Version, Name: "Old",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"server_url": "https://tools.example.com/mcp"},
	}); err != nil {
		t.Fatal(err)
	}
	// Sync installs the bundled version and moves the instance to it.
	if err := cat.Sync(ctx); err != nil {
		t.Fatalf("sync with an older installed version: %v", err)
	}
	latest, err := st.Latest(ctx, "mcp")
	if err != nil || latest.Version != m.Version {
		t.Fatalf("latest = %q, %v; want %q", latest.Version, err, m.Version)
	}
	inst, err := st.GetInstance(ctx, "mcp-old")
	if err != nil {
		t.Fatal(err)
	}
	if inst.PluginVersion != m.Version {
		t.Fatalf("instance still on %s, want %s", inst.PluginVersion, m.Version)
	}
}

// TestSyncKeepsNewerStoreVersion checks that startup sync skips the bundled
// source when the store already holds a newer version of the plugin, so a
// registry install is never downgraded or conflicted by the bundled copy.
func TestSyncKeepsNewerStoreVersion(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	meta, err := pluginmeta.Parse(strings.NewReader(WebScraper))
	if err != nil {
		t.Fatal(err)
	}
	// Install only a newer version from the store; the bundled row does not
	// exist yet.
	newer := strings.Replace(WebScraper, "version: "+meta.Version, "version: 99.0.0", 1)
	if newer == WebScraper {
		t.Fatal("version replacement did not change the source")
	}
	if _, err := st.InstallRegistry(ctx, plugins.ThirdPartyInput{Source: newer}); err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	latest, err := st.Latest(ctx, meta.ID)
	if err != nil || latest.Version != "99.0.0" {
		t.Fatalf("latest = %v, %v; want 99.0.0", latest, err)
	}
	if _, err := st.GetPlugin(ctx, meta.ID, meta.Version); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("bundled %s row was installed over the newer store version: %v", meta.Version, err)
	}
}
