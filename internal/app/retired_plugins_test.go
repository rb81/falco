// This file tests that retired bundled plugins are removed together with their accounts.
package app

import (
	"context"
	"errors"
	"testing"

	"falco/internal/plugins"
	"falco/internal/skills"
	"falco/internal/storage"
)

// TestRemoveRetiredPlugins installs a stand-in for a retired plugin with an
// account, removes it, and checks that repeating the call is harmless.
func TestRemoveRetiredPlugins(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, t.TempDir()+"/falco.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, skills.New(db))
	source := "/*\n---\nid: managed-local-files\nname: Old\nversion: 1.0.0\nadapter: files\nbackend: gone\npurpose: Old plugin.\nauthor: A\nauthor_url: https://example.com\npublished: \"2026-01-01\"\nlicence: MIT\npermissions:\n  helpers: []\nsettings: []\n---\n*/\nexport default {};\n"
	plugin, err := store.InstallBuiltIn(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "old", PluginID: plugin.ID, PluginVersion: plugin.Version, Name: "Old", Enabled: true, Deletable: true, ApprovePermissions: true, Access: "read"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := removeRetiredPlugins(ctx, store); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if _, err := store.GetInstance(ctx, "old"); err == nil {
		t.Fatal("retired plugin's account survived")
	}
	if err := store.Uninstall(ctx, "managed-local-files"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("plugin still installed: %v", err)
	}
}
