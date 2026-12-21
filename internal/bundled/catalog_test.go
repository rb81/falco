// These tests cover the bundled plugin catalog: protected plugins and seeds
// are installed at startup, optional plugins only when the user installs them,
// and an uninstalled plugin is not brought back by a later sync.
package bundled

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
			if _, has := cat.VoiceModule(m.ID); has {
				t.Errorf("%s: a remote plugin has no browser module", m.ID)
			}
			continue
		}
		b, ok := cat.VoiceModule(m.ID)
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
	if _, ok := cat.VoiceModule("smtp"); ok {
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
		"server_root": "/srv/account", "username": "falco", "password": "test-secret",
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
