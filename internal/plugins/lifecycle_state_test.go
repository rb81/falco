// This file tests switching a whole plugin on and off.
package plugins

import (
	"context"
	"errors"
	"testing"
)

// TestPluginEnabledOverridesInstances checks the plugin switch hides instances
// without changing their own switch, protected plugins stay on, and uninstall
// clears the state.
func TestPluginEnabledOverridesInstances(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	mk := func(id string, enabled bool) {
		t.Helper()
		if _, err := store.CreateInstance(ctx, CreateInstanceInput{ID: id, PluginID: "openai-compatible", PluginVersion: "1.0.0",
			Name: id, Enabled: enabled, Deletable: true, ApprovePermissions: true,
			Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "k-" + id}}); err != nil {
			t.Fatal(err)
		}
	}
	mk("on", true)
	mk("off", false)
	if on, err := store.PluginEnabled(ctx, "openai-compatible"); err != nil || !on {
		t.Fatalf("default = %v %v", on, err)
	}
	if err := store.SetPluginEnabled(ctx, "openai-compatible", false); err != nil {
		t.Fatal(err)
	}
	if in, _ := store.GetInstance(ctx, "on"); in.Enabled {
		t.Fatal("instance still enabled while plugin is disabled")
	}
	if err := store.SetPluginEnabled(ctx, "openai-compatible", true); err != nil {
		t.Fatal(err)
	}
	if in, _ := store.GetInstance(ctx, "on"); !in.Enabled {
		t.Fatal("instance not restored")
	}
	if in, _ := store.GetInstance(ctx, "off"); in.Enabled {
		t.Fatal("instance's own off switch was lost")
	}
	if err := store.SetPluginEnabled(ctx, "missing", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing plugin: %v", err)
	}
	store.Protect("openai-compatible")
	if err := store.SetPluginEnabled(ctx, "openai-compatible", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("protected: %v", err)
	}
	store.mu.Lock()
	delete(store.protected, "openai-compatible")
	store.mu.Unlock()
	if err := store.SetPluginEnabled(ctx, "openai-compatible", false); err != nil {
		t.Fatal(err)
	}
	if err := store.Uninstall(ctx, "openai-compatible"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM plugin_state`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("state rows after uninstall = %d %v", n, err)
	}
}
