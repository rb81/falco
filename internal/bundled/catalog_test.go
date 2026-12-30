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
	"falco/internal/pluginpkg"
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
// pinned in its metadata — per engine for a multi-engine plugin. If this fails
// after editing a module, update the module pin in the plugin's metadata (see
// docs/voice-plugins.md).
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
		check := func(engineID string, pin pluginmeta.VoiceFile) {
			b, ok := cat.VoiceModule(m.ID, engineID)
			sum := sha256.Sum256(b)
			if !ok || int64(len(b)) != pin.Size || hex.EncodeToString(sum[:]) != pin.SHA256 {
				t.Errorf("%s/%s: module does not match its pin", m.ID, engineID)
			}
		}
		if len(m.Voice.Engines) == 0 {
			check("", m.Voice.Module)
		} else {
			for _, e := range m.Voice.Engines {
				check(e.ID, e.Module)
			}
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

// TestLocalVoicePluginsParseAndMatchPins checks the two multi-engine voice
// plugin sources before their catalog entries land with the settings UI: the
// metadata parses, the engines carry the old plugins' voices and sources, the
// embedded modules match the pins, and the engine setting is a declared enum
// whose options are exactly the engine ids (seeds and the settings page save
// it through the normal, schema-checked paths).
func TestLocalVoicePluginsParseAndMatchPins(t *testing.T) {
	mods := map[string][]byte{
		"kokoro":    ttsLocalKokoroModule,
		"heart":     ttsLocalHeartModule,
		"moonshine": sttLocalMoonshineModule,
		"whisper":   sttLocalWhisperModule,
	}
	cases := []struct {
		source      string
		id          string
		kind        string
		engines     []string
		voices      map[string]int
		recommended bool
	}{
		{TTSLocal, "tts-local", "tts", []string{"kokoro", "heart"}, map[string]int{"kokoro": 5, "heart": 2}, false},
		{STTLocal, "stt-local", "stt", []string{"moonshine", "whisper"}, map[string]int{}, true},
	}
	for _, c := range cases {
		m, err := pluginmeta.Parse(strings.NewReader(c.source))
		if err != nil {
			t.Fatalf("%s: parse: %v", c.id, err)
		}
		if m.ID != c.id || m.Voice == nil || m.Voice.Kind != c.kind || m.Voice.Runtime != "browser" {
			t.Errorf("%s: unexpected metadata: %+v", c.id, m)
			continue
		}
		v := m.Voice
		if v.EngineSetting != "engine" || len(v.Engines) != len(c.engines) {
			t.Errorf("%s: engine setting or engines wrong: %+v", c.id, v)
			continue
		}
		if v.Recommended != c.recommended {
			t.Errorf("%s: recommended = %v, want %v", c.id, v.Recommended, c.recommended)
		}
		// The engine setting is declared as an enum of exactly the engine ids.
		var decl *pluginmeta.Setting
		for i := range m.Settings {
			if m.Settings[i].Name == v.EngineSetting {
				decl = &m.Settings[i]
			}
		}
		if decl == nil || decl.Type != "enum" || strings.Join(decl.Options, ",") != strings.Join(c.engines, ",") {
			t.Errorf("%s: engine setting not declared as an enum of the engine ids: %+v", c.id, decl)
		}
		for i, e := range v.Engines {
			if e.ID != c.engines[i] {
				t.Errorf("%s: engine %d is %q, want %q (order matters: the first is the default)", c.id, i, e.ID, c.engines[i])
			}
			if e.Label == "" || e.Detail == "" || e.Version == "" {
				t.Errorf("%s/%s: engine needs a label, detail and version", c.id, e.ID)
			}
			if len(e.Voices) != c.voices[e.ID] {
				t.Errorf("%s/%s: %d voices, want %d", c.id, e.ID, len(e.Voices), c.voices[e.ID])
			}
			if len(e.Sources) == 0 {
				t.Errorf("%s/%s: no sources carried over", c.id, e.ID)
			}
			b, ok := mods[e.ID]
			sum := sha256.Sum256(b)
			if !ok || int64(len(b)) != e.Module.Size || hex.EncodeToString(sum[:]) != e.Module.SHA256 {
				t.Errorf("%s/%s: module does not match its pin", c.id, e.ID)
			}
		}
		// The scanner must not block the new sources or their modules.
		for _, f := range pluginpkg.ScanSource(c.source, "", nil) {
			if f.Severity == pluginpkg.Block {
				t.Errorf("%s: %s", c.id, f.Text)
			}
		}
		for id, b := range mods {
			for _, f := range pluginpkg.ScanSource(string(b), pluginpkg.EngineModuleFile(id), nil) {
				if f.Severity == pluginpkg.Block {
					t.Errorf("%s module %s: %s", c.id, id, f.Text)
				}
			}
		}
	}
}

// TestLocalVoicePluginSeeds checks that installing the consolidated voice
// plugins creates their default instances with the engine setting chosen, and
// that the setting validates against the declared enum.
func TestLocalVoicePluginSeeds(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	for _, id := range []string{"tts-local", "stt-local"} {
		if err := cat.Install(ctx, id); err != nil {
			t.Fatalf("install %s: %v", id, err)
		}
	}
	tts, err := st.GetInstance(ctx, "tts-local")
	if err != nil || tts.Settings["engine"] != "kokoro" || !tts.Enabled || tts.Deletable {
		t.Errorf("tts seed: %+v, %v", tts, err)
	}
	stt, err := st.GetInstance(ctx, "stt-local")
	if err != nil || stt.Settings["engine"] != "moonshine" || !stt.Enabled {
		t.Errorf("stt seed: %+v, %v", stt, err)
	}
	if _, err := st.UpdateSettings(ctx, "tts-local", map[string]any{"engine": "zzz"}, nil, nil, nil); err == nil {
		t.Error("unknown engine setting accepted")
	}
	if _, err := st.UpdateSettings(ctx, "tts-local", map[string]any{"engine": "heart"}, nil, nil, nil); err != nil {
		t.Errorf("known engine setting refused: %v", err)
	}
}

// TestRetiredVoicePluginsAreNotOffered checks the retired single-engine voice
// plugins are neither offered nor installable, while their consolidated
// replacements are offered.
func TestRetiredVoicePluginsAreNotOffered(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	offers, err := cat.Offers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, o := range offers {
		found[o.ID] = true
	}
	for _, id := range RetiredVoicePluginIDs() {
		if found[id] {
			t.Errorf("retired plugin %s offered", id)
		}
		if err := cat.Install(ctx, id); !errors.Is(err, plugins.ErrNotFound) {
			t.Errorf("retired plugin %s installable: %v", id, err)
		}
	}
	if !found["tts-local"] || !found["stt-local"] {
		t.Errorf("consolidated plugins not offered: %+v", found)
	}
}
