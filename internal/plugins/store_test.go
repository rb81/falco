// These tests cover plugin installation, instance settings, secret isolation, redaction and runtime config.
package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/redact"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

const testInferencePlugin = `/*
---
id: openai-compatible
name: OpenAI-compatible
version: 1.0.0
adapter: inference
purpose: Chat with any OpenAI-compatible endpoint.
permissions:
  helpers: [http, log]
  destinations:
    - from_setting: base_url
  secret_bindings:
    - setting: api_key
      destination:
        from_setting: base_url
      header: Authorization
  raw_secrets: []
settings:
  - name: base_url
    label: Base URL
    type: url
    required: true
  - name: api_key
    label: API Key
    type: secret
skill: |
  Use this provider carefully.
supports: [temperature]
capabilities: [tools, streaming]
---
*/
export default { async chat(req) { return req; } };
`

func newPluginFixture(t *testing.T) (*Store, *skills.Store) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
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
	secStore, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	skillStore := skills.New(db)
	return NewStore(db, secStore, skillStore), skillStore
}

// TestPluginInstallAndSkillSeeding checks immutable digests, third-party gating and skill preservation.
func TestPluginInstallAndSkillSeeding(t *testing.T) {
	ctx := context.Background()
	store, skillStore := newPluginFixture(t)

	p, err := store.InstallBuiltIn(ctx, testInferencePlugin)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "openai-compatible" || !p.BuiltIn {
		t.Fatalf("unexpected plugin: %+v", p)
	}
	// Re-installing identical bytes succeeds and preserves user preferences.
	if err := skillStore.SetPreferences(ctx, "openai-compatible", "my pref"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	sk, err := skillStore.Get(ctx, "openai-compatible")
	if err != nil || sk.Preferences != "my pref" {
		t.Fatalf("skill preferences lost: %+v (%v)", sk, err)
	}

	// Installing same ID/version with changed bytes fails with ErrConflict.
	modified := strings.Replace(testInferencePlugin, "return req;", "return {};", 1)
	if _, err := store.InstallBuiltIn(ctx, modified); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on digest change, got %v", err)
	}
}

// TestInstanceSecretsRedactionAndApproval checks secret isolation, rotation, redactor limits and non-deletable Exa.
func TestInstanceSecretsRedactionAndApproval(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)

	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}

	// Secret exceeding redact.MaxSecretBytes must fail closed without saving.
	oversized := strings.Repeat("s", redact.MaxSecretBytes+1)
	_, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID:                 "bad-secret",
		PluginID:           "openai-compatible",
		PluginVersion:      "1.0.0",
		Name:               "Bad",
		Enabled:            true,
		Deletable:          true,
		ApprovePermissions: true,
		Settings: map[string]any{
			"base_url": "https://api.example.com/v1",
			"api_key":  oversized,
		},
	})
	if !errors.Is(err, ErrRedactionLimit) {
		t.Fatalf("expected ErrRedactionLimit, got %v", err)
	}
	if _, err := store.GetInstance(ctx, "bad-secret"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed instance should not exist, got %v", err)
	}

	// Non-deletable HTTP instance requires explicit ApproveHTTPInsecure for RuntimeConfig.
	inst, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID:                 "exa",
		PluginID:           "openai-compatible",
		PluginVersion:      "1.0.0",
		Name:               "Local",
		Enabled:            true,
		Deletable:          false,
		ApprovePermissions: true,
		Settings: map[string]any{
			"base_url": "http://127.0.0.1:8080/v1",
			"api_key":  "secret-alpha",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, hasKey := inst.Settings["api_key"]; hasKey || len(inst.ConfiguredSecrets) != 1 {
		t.Fatalf("secret leaked into non-secret Settings: %+v", inst)
	}
	if err := store.DeleteInstance(ctx, "exa"); !errors.Is(err, ErrConflict) {
		t.Fatalf("non-deletable instance was deleted: %v", err)
	}

	// Without ApproveHTTPInsecure, RuntimeConfig denies plain HTTP.
	if _, _, err := store.RuntimeConfig(ctx, "exa"); !errors.Is(err, ErrUnapproved) {
		t.Fatalf("expected ErrUnapproved for unapproved HTTP, got %v", err)
	}

	// Approve HTTP + Private, rotate secret, and verify RuntimeConfig & LiveRedactor.
	tr := true
	if _, err := store.UpdateSettings(ctx, "exa", map[string]any{
		"base_url": "http://127.0.0.1:8080/v1",
		"api_key":  "secret-beta",
	}, nil, &tr, &tr); err != nil {
		t.Fatal(err)
	}

	callCfg, jsSettings, err := store.RuntimeConfig(ctx, "exa")
	if err != nil {
		t.Fatal(err)
	}
	if _, has := jsSettings["api_key"]; has {
		t.Fatal("non-raw secret leaked into jsSettings")
	}
	if callCfg.Secrets["api_key"] != "secret-beta" || len(callCfg.Permissions.SecretBindings) != 1 ||
		!callCfg.Permissions.Destinations[0].AllowInsecureHTTP || !callCfg.Permissions.Destinations[0].AllowPrivate {
		t.Fatalf("unexpected runtime config: %+v", callCfg)
	}
	redacted, err := callCfg.Redactor.Redact("leak secret-beta here")
	if err != nil || redacted != "leak [REDACTED] here" {
		t.Fatalf("live redactor did not scrub rotated secret: %q (%v)", redacted, err)
	}
}

// TestUpdateSettingsKeepsStoredUndeclaredValues checks that a stored value the schema does not declare
// (host code saves one, such as an approved SFTP host-key pin) survives an update, and that user input
// cannot set such a name.
func TestUpdateSettingsKeepsStoredUndeclaredValues(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	inst, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Settings: map[string]any{"base_url": "https://example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = json_set(settings_json, '$.host_key_sha256', 'kept') WHERE id = ?`, inst.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateSettings(ctx, inst.ID, map[string]any{"base_url": "https://changed.example.com"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	after, err := store.GetInstance(ctx, inst.ID)
	if err != nil || after.Settings["base_url"] != "https://changed.example.com" || after.Settings["host_key_sha256"] != "kept" {
		t.Fatalf("stored undeclared value not kept: %+v %v", after.Settings, err)
	}
	if _, err := store.UpdateSettings(ctx, inst.ID, map[string]any{"base_url": "https://example.com", "host_key_sha256": "typed"}, nil, nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("typed undeclared setting accepted: %v", err)
	}
}

// TestRejectedSecretLeavesStateUnchanged verifies an unredactable secret rolls back the whole change
// and the previous live redactor snapshot keeps working.
func TestRejectedSecretLeavesStateUnchanged(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	inst, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Settings: map[string]any{"base_url": "https://example.com", "api_key": "old-secret-value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("x", redact.MaxSecretBytes+1)
	_, err = store.UpdateSettings(ctx, inst.ID, map[string]any{"base_url": "https://changed.example.com", "api_key": huge}, nil, nil, nil)
	if err == nil {
		t.Fatal("oversized secret accepted")
	}
	after, err := store.GetInstance(ctx, inst.ID)
	if err != nil || after.Settings["base_url"] != "https://example.com" {
		t.Fatalf("settings changed after rejected update: %+v %v", after.Settings, err)
	}
	snap := store.Redactor().Snapshot()
	if snap == nil {
		t.Fatal("live redactor was cleared by a rejected change")
	}
	if out, err := snap.Redact("old-secret-value"); err != nil || strings.Contains(out, "old-secret-value") {
		t.Fatalf("old secret no longer redacted: %q %v", out, err)
	}
}

// TestUpgradeInstances checks an instance moves to a newer built-in version
// when permissions and settings are unchanged, keeping its approval.
func TestUpgradeInstances(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "up", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Up", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
	}); err != nil {
		t.Fatal(err)
	}
	newer := strings.Replace(testInferencePlugin, "version: 1.0.0", "version: 1.1.0", 1)
	if _, err := store.InstallBuiltIn(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "openai-compatible", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, "up")
	if err != nil {
		t.Fatal(err)
	}
	if inst.PluginVersion != "1.1.0" || inst.ApprovedDigest != inst.PluginDigest {
		t.Fatalf("not upgraded and approved: %+v", inst)
	}
}

const testCalendarPlugin = `/*
---
id: test-calendar
name: Test calendar
version: 1.0.0
adapter: calendar
purpose: Exercise access levels.
permissions:
  helpers: [log]
---
*/
export default {};
`

// TestHealth checks that a check result is stored, replaced, bounded and
// removed together with its instance.
func TestHealth(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testCalendarPlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{ID: "cal", PluginID: "test-calendar", PluginVersion: "1.0.0", Name: "Cal", Enabled: true, Deletable: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.GetHealth(ctx, "cal"); ok || err != nil {
		t.Fatalf("never-checked instance: ok=%v err=%v", ok, err)
	}
	if err := store.SetHealth(ctx, "cal", "error", strings.Repeat("x", 900)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetHealth(ctx, "cal", "ok", ""); err != nil {
		t.Fatal(err)
	}
	if h, ok, _ := store.GetHealth(ctx, "cal"); !ok || h.State != "ok" || h.CheckedAt == "" {
		t.Fatalf("latest result must replace the earlier one: %+v", h)
	}
	if err := store.SetHealth(ctx, "cal", "maybe", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown state must be rejected, got %v", err)
	}
	if err := store.DeleteInstance(ctx, "cal"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetHealth(ctx, "cal"); ok {
		t.Fatal("health must go with the instance")
	}
}

// TestAccessLevels checks that calendar instances default to the least access,
// that levels can be changed, and that other adapters cannot have a level.
func TestAccessLevels(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testCalendarPlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	cal, err := store.CreateInstance(ctx, CreateInstanceInput{ID: "cal", PluginID: "test-calendar", PluginVersion: "1.0.0", Name: "Cal", Enabled: true, Deletable: true})
	if err != nil || cal.Access != "read" {
		t.Fatalf("new calendar instance must start read-only: %+v, %v", cal, err)
	}
	if err := store.SetAccess(ctx, "cal", "full"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetInstance(ctx, "cal"); got.Access != "full" {
		t.Fatalf("access = %q, want full", got.Access)
	}
	if err := store.SetAccess(ctx, "cal", "admin"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown level must be rejected, got %v", err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{ID: "bad", PluginID: "test-calendar", PluginVersion: "1.0.0", Name: "Bad", Access: "root"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown level at creation must be rejected, got %v", err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{ID: "m", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "M",
		Settings: map[string]any{"base_url": "https://example.com/v1"}, Access: "read"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an adapter without levels must reject a level, got %v", err)
	}
	if err := store.SetAccess(ctx, "cal", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty level must be rejected, got %v", err)
	}
	// A stored value that is not a known level must read as the least access.
	if _, err := store.db.ExecContext(ctx, `UPDATE instance_access SET level = 'garbage' WHERE instance_id = 'cal'`); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetInstance(ctx, "cal"); got.Access != "read" {
		t.Fatalf("corrupt level must read as least access, got %q", got.Access)
	}
	// Deleting the instance removes its access row.
	if err := store.DeleteInstance(ctx, "cal"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = store.db.QueryRowContext(ctx, `SELECT count(*) FROM instance_access`).Scan(&n)
	if n != 0 {
		t.Fatalf("access rows left after delete: %d", n)
	}
}

// TestUninstallLeavesNothingBehind checks that uninstalling removes every
// version, instance, secret and the skill, that protected plugins are refused,
// and that plugin rows stay immutable outside the uninstall path.
func TestUninstallLeavesNothingBehind(t *testing.T) {
	st, sk := newPluginFixture(t)
	ctx := context.Background()
	p, err := st.InstallBuiltIn(ctx, testInferencePlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(ctx, CreateInstanceInput{
		ID: "one", PluginID: p.ID, PluginVersion: p.Version, Name: "One", Enabled: true, Deletable: true,
		Settings: map[string]any{"base_url": "https://example.com/v1", "api_key": "sekret-value-123"}, ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `DELETE FROM plugins`); err == nil {
		t.Fatal("plugin rows must be immutable outside uninstall")
	}

	st.Protect(p.ID)
	if err := st.Uninstall(ctx, p.ID); !errors.Is(err, ErrProtected) || !errors.Is(err, ErrConflict) {
		t.Fatalf("protected plugin uninstall = %v", err)
	}
	st.mu.Lock()
	delete(st.protected, p.ID)
	st.mu.Unlock()

	if err := st.Uninstall(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Latest(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plugin still present: %v", err)
	}
	if _, err := st.GetInstance(ctx, "one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("instance still present: %v", err)
	}
	if has, err := sk.Has(ctx, p.ID); err != nil || has {
		t.Fatalf("skill still present: %v %v", has, err)
	}
	for _, table := range []string{"plugins", "plugin_instances", "instance_access", "instance_health", "plugin_removal"} {
		var n int
		if err := st.db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s still has %d rows (%v)", table, n, err)
		}
	}
	var secretsLeft int
	if err := st.db.QueryRowContext(ctx, `SELECT count(*) FROM secrets`).Scan(&secretsLeft); err == nil && secretsLeft != 0 {
		t.Fatalf("%d secrets left", secretsLeft)
	}
	if err := st.Uninstall(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second uninstall = %v", err)
	}
}

// TestListPluginsByAdapter checks the newest version per plugin is returned.
func TestListPluginsByAdapter(t *testing.T) {
	st, _ := newPluginFixture(t)
	ctx := context.Background()
	if _, err := st.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InstallBuiltIn(ctx, strings.Replace(testInferencePlugin, "version: 1.0.0", "version: 1.1.0", 1)); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListPlugins(ctx, "inference")
	if err != nil || len(got) != 1 || got[0].Version != "1.1.0" {
		t.Fatalf("inference plugins = %+v, %v", got, err)
	}
	if got, err := st.ListPlugins(ctx, "calendar"); err != nil || len(got) != 0 {
		t.Fatalf("calendar plugins = %+v, %v", got, err)
	}
}

// TestUninstallRefusedWhileInUse checks a refused uninstall changes nothing.
func TestUninstallRefusedWhileInUse(t *testing.T) {
	for _, role := range []string{"worker", "guardian"} {
		t.Run(role, func(t *testing.T) { uninstallRefusedFor(t, role) })
	}
}

// uninstallRefusedFor runs the check with one model role using the instance.
func uninstallRefusedFor(t *testing.T, role string) {
	st, _ := newPluginFixture(t)
	ctx := context.Background()
	p, err := st.InstallBuiltIn(ctx, testInferencePlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(ctx, CreateInstanceInput{
		ID: "one", PluginID: p.ID, PluginVersion: p.Version, Name: "One", Enabled: true, Deletable: true,
		Settings: map[string]any{"base_url": "https://example.com/v1"}, ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO model_roles(role, instance_id, model, updated_at) VALUES (?,'one','m','now')`, role); err != nil {
		t.Fatal(err)
	}
	if err := st.Uninstall(ctx, p.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("uninstall while in use = %v", err)
	}
	if _, err := st.GetInstance(ctx, "one"); err != nil {
		t.Fatalf("instance lost after refused uninstall: %v", err)
	}
	if _, err := st.Latest(ctx, p.ID); err != nil {
		t.Fatalf("plugin lost after refused uninstall: %v", err)
	}
}

// upgradeTarget builds version 1.1.0 of the test plugin with one extra
// destination and a renamed setting, to exercise migration and approval.
func upgradeTarget() string {
	s := strings.Replace(testInferencePlugin, "version: 1.0.0", "version: 1.1.0", 1)
	s = strings.Replace(s, "    - from_setting: base_url\n", "    - from_setting: base_url\n    - url: https://lists.example.com/models\n", 1)
	return strings.Replace(s, "settings:\n", "upgrades:\n  - version: 1.1.0\n    set: { region: eu }\nsettings:\n  - name: region\n    label: Region\n    type: string\n", 1)
}

// TestUpgradeNeedsApprovalForNewAccess checks that a version asking for more
// stays pending until ApplyUpgrade, and that the upgrade rules then migrate the
// settings and re-pin the approval.
func TestUpgradeNeedsApprovalForNewAccess(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "up", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Up", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, upgradeTarget()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "openai-compatible", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.GetInstance(ctx, "up")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("moved without approval: %s", inst.PluginVersion)
	}
	pending, err := store.PendingUpgrade(ctx, "up")
	if err != nil || pending == nil || pending.Version != "1.1.0" || len(pending.Additions) != 1 ||
		!strings.Contains(pending.Additions[0], "lists.example.com") {
		t.Fatalf("pending upgrade: %+v %v", pending, err)
	}
	if err := store.ApplyUpgrade(ctx, "up", ""); err != nil {
		t.Fatal(err)
	}
	inst, _ = store.GetInstance(ctx, "up")
	if inst.PluginVersion != "1.1.0" || inst.ApprovedDigest != inst.PluginDigest || inst.Settings["region"] != "eu" ||
		inst.Settings["base_url"] != "https://api.example.com/v1" {
		t.Fatalf("not upgraded and migrated: %+v", inst)
	}
	if pending, _ := store.PendingUpgrade(ctx, "up"); pending != nil {
		t.Fatalf("still pending: %+v", pending)
	}
}

// TestApplyUpgradeRefusesStaleReview checks that the approval is pinned to
// the version the user reviewed: when the waiting update has moved on since
// the review, the apply is refused instead of pinning the approval to a plan
// the user never saw.
func TestApplyUpgradeRefusesStaleReview(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "up", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Up", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, upgradeTarget()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "openai-compatible", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyUpgrade(ctx, "up", "1.0.5"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale review error = %v, want ErrConflict", err)
	}
	inst, _ := store.GetInstance(ctx, "up")
	if inst.PluginVersion != "1.0.0" {
		t.Fatalf("moved on a stale review: %s", inst.PluginVersion)
	}
	if err := store.ApplyUpgrade(ctx, "up", "1.1.0"); err != nil {
		t.Fatalf("apply of the reviewed version: %v", err)
	}
	inst, _ = store.GetInstance(ctx, "up")
	if inst.PluginVersion != "1.1.0" {
		t.Fatalf("not upgraded: %s", inst.PluginVersion)
	}
}

// TestLatestPicksHighestSemver checks that Latest returns the highest
// semantic version installed, not the most recently written row and not the
// string-greatest version: 0.10.0 ranks above 0.9.0, and a row installed
// later at an older version does not win.
func TestLatestPicksHighestSemver(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	for _, v := range []string{"0.9.0", "1.0.0", "0.10.0"} {
		src := strings.Replace(testInferencePlugin, "version: 1.0.0", "version: "+v, 1)
		if _, err := store.InstallBuiltIn(ctx, src); err != nil {
			t.Fatal(err)
		}
	}
	p, err := store.Latest(ctx, "openai-compatible")
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "1.0.0" {
		t.Fatalf("Latest = %s, want the highest semver 1.0.0", p.Version)
	}
	// The string-order trap on its own: 0.10.0 installed before 0.9.0.
	store2, _ := newPluginFixture(t)
	for _, v := range []string{"0.10.0", "0.9.0"} {
		src := strings.Replace(testInferencePlugin, "version: 1.0.0", "version: "+v, 1)
		if _, err := store2.InstallBuiltIn(ctx, src); err != nil {
			t.Fatal(err)
		}
	}
	p, err = store2.Latest(ctx, "openai-compatible")
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "0.10.0" {
		t.Fatalf("Latest = %s, want 0.10.0 above 0.9.0", p.Version)
	}
}

// TestUpgradeInboundNeedsApproval keeps receiving disabled until the user
// accepts a channel version that adds inbound capability.
func TestUpgradeInboundNeedsApproval(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	source := notesPlugin("1.0.0", "content")
	if _, err := store.InstallBuiltIn(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "mail", PluginID: "notes", PluginVersion: "1.0.0", Name: "Mail",
		Enabled: true, Deletable: true, Access: "read", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(source, "version: 1.0.0", "version: 1.1.0", 1)
	next = strings.Replace(next, "\nrecords:", "\ninbound:\n  scale: [malicious, benign]\n  checks: [Phishing]\n  quarantine_at: malicious\nrecords:", 1)
	if _, err := store.InstallBuiltIn(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.0.0" {
		t.Fatalf("receiving added without approval: %+v %v", inst, err)
	}
	pending, err := store.PendingUpgrade(ctx, "mail")
	if err != nil || pending == nil || !strings.Contains(strings.Join(pending.Additions, " "), "receive incoming messages") {
		t.Fatalf("missing inbound approval notice: %+v %v", pending, err)
	}
	if err := store.ApplyUpgrade(ctx, "mail", ""); err != nil {
		t.Fatal(err)
	}
	inst, err = store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.1.0" || inst.ApprovedDigest != inst.PluginDigest {
		t.Fatalf("approved inbound upgrade: %+v %v", inst, err)
	}
}

// TestUpgradeAttachmentsNeedsApproval keeps file-sending authority behind consent.
func TestUpgradeAttachmentsNeedsApproval(t *testing.T) {
	ctx := t.Context()
	store, _ := newPluginFixture(t)
	source := notesPlugin("1.0.0", "content")
	if _, err := store.InstallBuiltIn(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "mail", PluginID: "notes", PluginVersion: "1.0.0", Name: "Mail",
		Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	next := strings.Replace(source, "version: 1.0.0", "version: 1.1.0", 1)
	next = strings.Replace(next, "\nrecords:", "\nattachments: true\nrecords:", 1)
	if _, err := store.InstallBuiltIn(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.0.0" {
		t.Fatalf("attachment upgrade bypassed approval: %+v %v", inst, err)
	}
	pending, err := store.PendingUpgrade(ctx, "mail")
	if err != nil || pending == nil || !strings.Contains(strings.Join(pending.Additions, " "), "send file attachments") {
		t.Fatalf("missing file approval notice: %+v %v", pending, err)
	}
	if err := store.ApplyUpgrade(ctx, "mail", ""); err != nil {
		t.Fatal(err)
	}
	inst, err = store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.1.0" || inst.ApprovedDigest != inst.PluginDigest {
		t.Fatalf("approved attachment upgrade: %+v %v", inst, err)
	}
}

// oauthNotesPlugin builds a channel plugin whose settings include the string
// and secret settings an OAuth broker declaration and a header binding need.
// extra is inserted into the metadata before the settings block, so a later
// version can add the oauth declaration and header bindings.
func oauthNotesPlugin(version, extra string) string {
	return `/*
---
id: notes
name: Notes
version: ` + version + `
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log, http]
  destinations:
    - url: https://api.example.com
  secret_bindings:
    - setting: tok
      destination:
        url: https://api.example.com
      header: Authorization
` + extra + `settings:
  - name: cid
    label: Client ID
    type: string
  - name: tok
    label: Token
    type: secret
  - name: conf
    label: Extra headers
    type: string
records:
  notes:
    fields:
      body: { class: content, type: string }
---
*/
export default {};
`
}

// oauthUpgradeExtra is what a later version adds: a browser sign-in
// declaration that reuses the existing settings, and a header binding over
// the pasted configuration setting.
const oauthUpgradeExtra = `  header_bindings:
    - from_setting: conf
      destination:
        url: https://api.example.com
oauth:
  authorization_url: https://api.example.com/auth
  token_url: https://api.example.com/token
  scope: s
  client_id_setting: cid
  refresh_token_setting: tok
`

// TestUpgradeOAuthAndHeaderBindingsNeedApproval keeps browser sign-in and
// pasted-header secret injection behind consent when a new version adds them,
// even when the declaration reuses settings the old version already had.
func TestUpgradeOAuthAndHeaderBindingsNeedApproval(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, oauthNotesPlugin("1.0.0", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "mail", PluginID: "notes", PluginVersion: "1.0.0", Name: "Mail",
		Enabled: true, Deletable: true, ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, oauthNotesPlugin("1.1.0", oauthUpgradeExtra)); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "notes", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.0.0" {
		t.Fatalf("sign-in and header bindings added without approval: %+v %v", inst, err)
	}
	pending, err := store.PendingUpgrade(ctx, "mail")
	joined := ""
	if pending != nil {
		joined = strings.Join(pending.Additions, " ")
	}
	if err != nil || pending == nil || !strings.Contains(joined, "sign in") || !strings.Contains(joined, "header") {
		t.Fatalf("missing approval notice: %+v %v", pending, err)
	}
	if err := store.ApplyUpgrade(ctx, "mail", ""); err != nil {
		t.Fatal(err)
	}
	inst, err = store.GetInstance(ctx, "mail")
	if err != nil || inst.PluginVersion != "1.1.0" || inst.ApprovedDigest != inst.PluginDigest {
		t.Fatalf("approved upgrade: %+v %v", inst, err)
	}
}

// TestBlockedUpgradeIsReported checks that an instance whose saved settings do
// not fit the new version is reported as blocked instead of staying behind
// silently, and that ApplyUpgrade refuses it.
func TestBlockedUpgradeIsReported(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "bl", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Bl", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
	}); err != nil {
		t.Fatal(err)
	}
	// The new version requires a setting that no rule fills in.
	next := strings.Replace(testInferencePlugin, "version: 1.0.0", "version: 1.1.0", 1)
	next = strings.Replace(next, "settings:\n", "settings:\n  - name: region\n    label: Region\n    type: string\n    required: true\n", 1)
	if _, err := store.InstallBuiltIn(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.UpgradeInstances(ctx, "openai-compatible", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	pending, err := store.PendingUpgrade(ctx, "bl")
	if err != nil || pending == nil || pending.Blocked == "" {
		t.Fatalf("a blocked upgrade must be reported: %+v %v", pending, err)
	}
	if err := store.ApplyUpgrade(ctx, "bl", ""); err == nil {
		t.Fatal("a blocked upgrade must be refused")
	}
	if inst, _ := store.GetInstance(ctx, "bl"); inst.PluginVersion != "1.0.0" {
		t.Fatalf("moved despite being blocked: %s", inst.PluginVersion)
	}
}

// TestRuntimeConfigRebuildsRedactorSnapshot checks that RuntimeConfig still
// rebuilds the live redactor from the stored secrets (now outside the store
// lock) when the snapshot has gone stale, so a call never runs with a
// redactor that misses a stored secret.
func TestRuntimeConfigRebuildsRedactorSnapshot(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "exa", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Local",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "secret-alpha"},
	}); err != nil {
		t.Fatal(err)
	}
	// Replace the live snapshot with one that covers nothing, as if it had
	// gone stale.
	empty, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	store.redactor.current.Store(empty)

	call, _, err := store.RuntimeConfig(ctx, "exa")
	if err != nil {
		t.Fatal(err)
	}
	out, err := call.Redactor.Redact("leak secret-alpha here")
	if err != nil || out != "leak [REDACTED] here" {
		t.Fatalf("rebuilt redactor did not scrub the stored secret: %q (%v)", out, err)
	}
}

// redactorTestStore installs the inference test plugin and creates one
// approved instance with a stored secret, for the redactor snapshot tests.
func redactorTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "alpha-secret"},
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestRuntimeConfigContendedRebuilds regresses the retry-herd availability
// bug: four overlapping RuntimeConfig calls whose snapshot builds all lose
// their compare-and-swap to a concurrently installed newer snapshot must still
// succeed, each with exactly one build attempt — no spurious failure and no
// retry herd, because phase two reads the live snapshot under the lock anyway.
func TestRuntimeConfigContendedRebuilds(t *testing.T) {
	ctx := context.Background()
	store := redactorTestStore(t)

	orig := buildRedactorFn
	defer func() { buildRedactorFn = orig }()
	var mu sync.Mutex
	arrived, calls := 0, 0
	barrier := make(chan struct{})
	buildRedactorFn = func(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
		r, err := orig(ctx, sec)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		calls++
		arrived++
		if arrived == 4 {
			close(barrier)
		}
		mu.Unlock()
		<-barrier // all four builds overlap before any install lands
		// Simulate a concurrent rebuild installing a newer snapshot, so every
		// compare-and-swap of this generation loses.
		newer, err := orig(ctx, sec)
		if err != nil {
			return nil, err
		}
		store.redactor.current.Store(newer)
		return r, nil
	}

	var wg sync.WaitGroup
	errs := make([]error, 4)
	redactors := make([]*redact.Redactor, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			call, _, err := store.RuntimeConfig(ctx, "i1")
			errs[i] = err
			if err == nil {
				redactors[i] = call.Redactor
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d failed under contention: %v", i, err)
		}
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 4 {
		t.Fatalf("expected exactly one build attempt per call (no retry herd), got %d builds for 4 calls", got)
	}
	for i, r := range redactors {
		out, err := r.Redact("leak alpha-secret here")
		if err != nil || out != "leak [REDACTED] here" {
			t.Fatalf("call %d redactor does not cover the stored secret: %q (%v)", i, out, err)
		}
	}
}

// TestFreshenRedactorCancellationKeepsSnapshot checks that a canceled or
// deadline-exceeded build returns the context error but keeps the previous
// snapshot: a canceled read says nothing about whether the secrets are
// redactable, so it must not clear the global snapshot.
func TestFreshenRedactorCancellationKeepsSnapshot(t *testing.T) {
	ctx := context.Background()
	store := redactorTestStore(t)
	before := store.Redactor().Snapshot()
	if before == nil {
		t.Fatal("no live snapshot after create")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.freshenRedactor(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled build = %v, want context.Canceled", err)
	}
	if store.Redactor().Snapshot() != before {
		t.Fatal("canceled build cleared or replaced the live snapshot")
	}

	deadline, dcancel := context.WithDeadline(ctx, time.Now().Add(-time.Minute))
	defer dcancel()
	if err := store.freshenRedactor(deadline); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline build = %v, want context.DeadlineExceeded", err)
	}
	if store.Redactor().Snapshot() != before {
		t.Fatal("deadline build cleared or replaced the live snapshot")
	}

	out, err := store.Redactor().Snapshot().Redact("leak alpha-secret here")
	if err != nil || out != "leak [REDACTED] here" {
		t.Fatalf("preserved snapshot no longer redacts: %q (%v)", out, err)
	}
}

// TestRebuildRedactorCancellationKeepsSnapshot checks the same rule on the
// RefreshRedactor path, which returns the built snapshot to its caller.
func TestRebuildRedactorCancellationKeepsSnapshot(t *testing.T) {
	ctx := context.Background()
	store := redactorTestStore(t)
	before := store.Redactor().Snapshot()
	if before == nil {
		t.Fatal("no live snapshot after create")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.rebuildRedactor(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled rebuild = %v, want context.Canceled", err)
	}
	if store.Redactor().Snapshot() != before {
		t.Fatal("canceled rebuild cleared or replaced the live snapshot")
	}
}

// TestFreshenRedactorRealErrorClearsSnapshot preserves the fail-closed rule on
// the RuntimeConfig path: an error that indicates the secret set itself is
// unreadable still clears the live snapshot when it is unchanged.
func TestFreshenRedactorRealErrorClearsSnapshot(t *testing.T) {
	ctx := context.Background()
	store := redactorTestStore(t)
	if store.Redactor().Snapshot() == nil {
		t.Fatal("no live snapshot after create")
	}

	orig := buildRedactorFn
	defer func() { buildRedactorFn = orig }()
	buildRedactorFn = func(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
		return nil, errors.New("secret decrypt failed")
	}
	if err := store.freshenRedactor(ctx); err == nil {
		t.Fatal("real build error must fail the call")
	}
	if store.Redactor().Snapshot() != nil {
		t.Fatal("live snapshot was kept after a real build error")
	}
}

// TestCreateInstanceRefusesSlashID checks that instance IDs follow the shared
// rule (records.ValidInstanceID): the slash that separates an instance from
// the rest of a content ref is refused at creation, so no instance can exist
// that record storage refuses to bind.
func TestCreateInstanceRefusesSlashID(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a/b", "a b", "a\tb", "a\nb", "a\x00b"} {
		_, err := store.CreateInstance(ctx, CreateInstanceInput{
			ID: id, PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "Bad", Enabled: true, Deletable: true,
			ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
		})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("instance id %q: error = %v, want ErrInvalid", id, err)
		}
	}
}

// TestRuntimeConfigSharesRequestRegistry checks that every call RuntimeConfig
// builds carries the store's one request registry, so request IDs are
// correlated in a single shared registry across all adapters instead of a
// fresh per-call registry that correlates nothing.
func TestRuntimeConfigSharesRequestRegistry(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "r1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "R", Enabled: true, Deletable: true,
		ApprovePermissions: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
	}); err != nil {
		t.Fatal(err)
	}
	first, _, err := store.RuntimeConfig(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := store.RuntimeConfig(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if first.Registry == nil || first.Registry != second.Registry {
		t.Fatal("RuntimeConfig calls do not share one request registry")
	}
}
