// Tests for feature plugins (instances: false): the core keeps one hidden
// instance per feature plugin, adopts an existing one, refuses manual
// account creation, and removes the instance on uninstall.
package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// featurePlugin is a minimal feature plugin source.
const featurePlugin = `/*
---
id: feature-test
name: Feature test
version: 1.0.0
adapter: reading
purpose: Test feature plugin.
instances: false
permissions:
  helpers: [crypto]
---
*/
export default { async fetch(req) { return {}; } };
`

func TestFeaturePluginLifecycle(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)

	p, err := store.InstallBuiltIn(ctx, featurePlugin)
	if err != nil {
		t.Fatal(err)
	}
	// The install created the one hidden instance, approved and not deletable.
	all, err := store.ListInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != p.ID || all[0].PluginID != p.ID {
		t.Fatalf("instances after install: %+v", all)
	}
	inst := all[0]
	if !inst.Enabled || inst.Deletable || inst.ApprovedDigest != inst.PluginDigest {
		t.Fatalf("hidden instance state: %+v", inst)
	}

	// Manual account creation is refused.
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "extra", PluginID: p.ID, PluginVersion: p.Version, Name: "Extra", Enabled: true, Deletable: true,
		ApprovePermissions: true,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual instance for a feature plugin: %v", err)
	}

	// Reinstalling the same version adopts the existing instance instead of
	// duplicating it.
	if _, err := store.InstallBuiltIn(ctx, featurePlugin); err != nil {
		t.Fatal(err)
	}
	all, _ = store.ListInstances(ctx)
	if len(all) != 1 {
		t.Fatalf("instances after reinstall: %+v", all)
	}

	// A newer version moves the hidden instance with the plugin.
	newer := strings.Replace(featurePlugin, "version: 1.0.0", "version: 1.1.0", 1)
	if _, err := store.InstallBuiltIn(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, p.ID, "1.1.0"); err != nil {
		t.Fatal(err)
	}
	moved, err := store.GetInstance(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.PluginVersion != "1.1.0" {
		t.Fatalf("instance version after upgrade: %s", moved.PluginVersion)
	}

	// Uninstalling removes the hidden instance.
	if err := store.Uninstall(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	all, _ = store.ListInstances(ctx)
	if len(all) != 0 {
		t.Fatalf("instances after uninstall: %+v", all)
	}
}

// TestFeaturePluginAdoptsExistingInstance checks that a feature plugin
// installed over an existing single instance keeps it (and its data).
func TestFeaturePluginAdoptsExistingInstance(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)

	// Install the same plugin first as an account plugin (no instances key),
	// create one instance, then reinstall it as a feature plugin.
	account := strings.Replace(featurePlugin, "instances: false\n", "", 1)
	p, err := store.InstallBuiltIn(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "mine", PluginID: p.ID, PluginVersion: p.Version, Name: "Mine", Enabled: true, Deletable: true,
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	// The feature variant is a newer version (plugin rows are immutable).
	featureNewer := strings.Replace(featurePlugin, "version: 1.0.0", "version: 1.1.0", 1)
	if _, err := store.InstallBuiltIn(ctx, featureNewer); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != "mine" {
		t.Fatalf("existing instance not adopted: %+v", all)
	}
}
