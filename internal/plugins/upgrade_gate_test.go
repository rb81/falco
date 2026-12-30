// This file tests the upgrade gate's declaration checks: a new version that
// adds or changes a capability declaration waits for the owner's review, and
// one that changes the plugin's adapter or backend is refused outright.
package plugins

import (
	"context"
	"strings"
	"testing"
)

// gatePlugin builds a minimal channel plugin at the given version with the
// extra front matter lines supplied by the caller.
func gatePlugin(version, extra string) string {
	return `/*
---
id: gate-notes
name: Gate Notes
version: ` + version + `
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log]
` + extra + `---
*/
export default {};
`
}

// gateFixture installs gate-notes 1.0.0 with one approved instance.
func gateFixture(t *testing.T, v1Extra string) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, gatePlugin("1.0.0", v1Extra)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "g1", PluginID: "gate-notes", PluginVersion: "1.0.0", Name: "G",
		Enabled: true, Deletable: true, Access: "read", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	return store, ctx
}

// installGateV2 installs gate-notes 1.1.0 with the given extra front matter.
func installGateV2(t *testing.T, ctx context.Context, store *Store, extra string) {
	t.Helper()
	if _, err := store.InstallBuiltIn(ctx, gatePlugin("1.1.0", extra)); err != nil {
		t.Fatal(err)
	}
}

// pendingAdditions returns the joined addition words of the instance's
// pending upgrade, or "" when there is none.
func pendingAdditions(t *testing.T, ctx context.Context, store *Store, instanceID string) string {
	t.Helper()
	pending, err := store.PendingUpgrade(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if pending == nil {
		return ""
	}
	return strings.Join(pending.Additions, " | ")
}

// TestUpgradeChangedInboundNeedsApproval keeps a changed inbound declaration
// (here the receive_only flip that adds a send tool) behind the owner's review.
func TestUpgradeChangedInboundNeedsApproval(t *testing.T) {
	inboundV1 := "inbound:\n  scale: [malicious, benign]\n  checks: [Phishing]\n  quarantine_at: malicious\n  receive_only: true\n"
	store, ctx := gateFixture(t, inboundV1)
	installGateV2(t, ctx, store, strings.Replace(inboundV1, "receive_only: true", "receive_only: false", 1))

	if err := store.UpgradeInstances(ctx, "gate-notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "g1")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("changed inbound moved without approval: %s", inst.PluginVersion)
	}
	if got := pendingAdditions(t, ctx, store, "g1"); !strings.Contains(got, "receive incoming messages") {
		t.Fatalf("missing inbound notice: %q", got)
	}
}

// TestUpgradeActionAndRepliesNeedApproval keeps new agent-facing tools and
// the replies capability behind the owner's review.
func TestUpgradeActionAndRepliesNeedApproval(t *testing.T) {
	store, ctx := gateFixture(t, "")
	installGateV2(t, ctx, store, "actions:\n  - { name: ping, description: Ping the service, class: read }\nreplies: true\n")

	if err := store.UpgradeInstances(ctx, "gate-notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "g1")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("new action moved without approval: %s", inst.PluginVersion)
	}
	got := pendingAdditions(t, ctx, store, "g1")
	if !strings.Contains(got, "use the ping tool") || !strings.Contains(got, "send replies in a conversation") {
		t.Fatalf("missing action/replies notices: %q", got)
	}
}

// TestUpgradeAdapterChangeRefused refuses to move an instance to a version
// that declares a different adapter under the same plugin id.
func TestUpgradeAdapterChangeRefused(t *testing.T) {
	store, ctx := gateFixture(t, "")
	other := strings.Replace(gatePlugin("1.1.0", ""), "adapter: channel", "adapter: calendar", 1)
	other = strings.Replace(other, "identifiers: [email]\n", "", 1)
	if _, err := store.InstallBuiltIn(ctx, other); err != nil {
		t.Fatal(err)
	}

	if err := store.UpgradeInstances(ctx, "gate-notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "g1")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("adapter change moved the instance: %s", inst.PluginVersion)
	}
	if err := store.ApplyUpgrade(ctx, "g1", ""); err == nil {
		t.Fatal("ApplyUpgrade accepted an adapter change")
	}
}

// TestUpgradeBackendChangeRefused refuses to move a files instance to a
// version that selects a different host backend.
func TestUpgradeBackendChangeRefused(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	filesPlugin := func(version, backend string) string {
		return `/*
---
id: gate-files
name: Gate Files
version: ` + version + `
adapter: files
backend: ` + backend + `
purpose: Store files.
permissions:
  helpers: [log]
---
*/
export default {};
`
	}
	if _, err := store.InstallBuiltIn(ctx, filesPlugin("1.0.0", "alpha")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "f1", PluginID: "gate-files", PluginVersion: "1.0.0", Name: "F",
		Enabled: true, Deletable: true, Access: "read", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, filesPlugin("1.1.0", "beta")); err != nil {
		t.Fatal(err)
	}

	if err := store.UpgradeInstances(ctx, "gate-files", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "f1")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("backend change moved the instance: %s", inst.PluginVersion)
	}
	if err := store.ApplyUpgrade(ctx, "f1", ""); err == nil {
		t.Fatal("ApplyUpgrade accepted a backend change")
	}
}

// TestUpgradeRequiredSecretNeedsApproval keeps the move waiting when the new
// version requires a secret setting the instance does not hold, instead of
// moving it to a version it cannot run.
func TestUpgradeRequiredSecretNeedsApproval(t *testing.T) {
	store, ctx := gateFixture(t, "")
	v2 := strings.Replace(gatePlugin("1.1.0", "settings:\n  - { name: api_key, label: Key, type: secret, required: true }\n"),
		"  helpers: [log]\n", "  helpers: [log]\n  raw_secrets: [api_key]\n", 1)
	if _, err := store.InstallBuiltIn(ctx, v2); err != nil {
		t.Fatal(err)
	}

	if err := store.UpgradeInstances(ctx, "gate-notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "g1")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("missing required secret moved without approval: %s", inst.PluginVersion)
	}
	if got := pendingAdditions(t, ctx, store, "g1"); !strings.Contains(got, "fill in the required secret api_key") {
		t.Fatalf("missing required-secret notice: %q", got)
	}
}
