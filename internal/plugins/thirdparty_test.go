// This file tests plugins the user adds: origin rules, extra files, upgrades,
// removal and the append-only event log.
package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// userPlugin returns a valid user-added plugin source with the given id and version.
func userPlugin(id, version string) string {
	s := strings.Replace(testInferencePlugin, "id: openai-compatible", "id: "+id, 1)
	return strings.Replace(s, "version: 1.0.0", "version: "+version, 1)
}

// events reads the event log as "action:origin:plugin@version" strings.
func events(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT action, origin, plugin_id, version FROM plugin_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a, o, id, v string
		if err := rows.Scan(&a, &o, &id, &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, a+":"+o+":"+id+"@"+v)
	}
	return out
}

// TestThirdPartyOrigin checks that user-added and official plugins never replace each other.
func TestThirdPartyOrigin(t *testing.T) {
	ctx := context.Background()
	s, _ := newPluginFixture(t)
	if _, err := s.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("openai-compatible", "9.0.0")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("an official id must not be taken: %v", err)
	}
	p, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.2.0"), Files: map[string][]byte{"module.js": []byte("export {}")}})
	if err != nil || p.BuiltIn {
		t.Fatalf("install: %+v %v", p, err)
	}
	if _, err := s.InstallBuiltIn(ctx, userPlugin("mine", "2.0.0")); !errors.Is(err, ErrConflict) {
		t.Fatalf("an official plugin must not replace the user's: %v", err)
	}
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.1.0")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a downgrade must be refused: %v", err)
	}
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.2.0") + "\n// changed"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same version with other code must be refused: %v", err)
	}
	for _, name := range []string{"../module.js", "Module.js", "", strings.Repeat("a", 65)} {
		if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("other", "1.0.0"), Files: map[string][]byte{name: nil}}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("file name %q must be refused: %v", name, err)
		}
	}
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.3.0")}); err != nil {
		t.Fatalf("a newer version must install: %v", err)
	}
}

// TestThirdPartyFilesAndRemoval checks stored files and that removal erases
// the plugin but keeps the event log.
func TestThirdPartyFilesAndRemoval(t *testing.T) {
	ctx := context.Background()
	s, _ := newPluginFixture(t)
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.0.0"), Files: map[string][]byte{"module.js": []byte("one")}}); err != nil {
		t.Fatal(err)
	}
	if b, ok, err := s.File(ctx, "mine", "module.js"); err != nil || !ok || string(b) != "one" {
		t.Fatalf("file: %q %v %v", b, ok, err)
	}
	if _, ok, _ := s.File(ctx, "mine", "other.js"); ok {
		t.Fatal("unknown file found")
	}
	if err := s.Uninstall(ctx, "mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Latest(ctx, "mine"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plugin still there: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM plugin_files`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("files left behind: %d %v", n, err)
	}
	got := strings.Join(events(t, s), ",")
	if got != "installed:third_party:mine@1.0.0,removed:third_party:mine@" {
		t.Fatalf("event log: %s", got)
	}
	if _, err := s.db.Exec(`DELETE FROM plugin_events`); err == nil {
		t.Fatal("the event log must not be erasable")
	}
	if _, err := s.db.Exec(`UPDATE plugin_events SET plugin_id = 'x'`); err == nil {
		t.Fatal("the event log must not be editable")
	}
}

// TestThirdPartyInstancesUpgrade checks that an instance of a user-added
// plugin moves to a newer version of the same plugin, like an official one.
func TestThirdPartyInstancesUpgrade(t *testing.T) {
	ctx := context.Background()
	s, _ := newPluginFixture(t)
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.0.0")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateInstance(ctx, CreateInstanceInput{
		ID: "m1", PluginID: "mine", PluginVersion: "1.0.0", Name: "mine",
		Settings: map[string]any{"base_url": "https://example.com", "api_key": "secret-value-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: userPlugin("mine", "1.1.0")}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpgradeInstances(ctx, "mine", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	if inst, err := s.GetInstance(ctx, "m1"); err != nil || inst.PluginVersion != "1.1.0" {
		t.Fatalf("instance did not move: %+v %v", inst, err)
	}
}

// TestPluginTemplateUsesRunningVersion checks a card is filled from the
// template of the version that replied, not from a newer installed one.
func TestPluginTemplateUsesRunningVersion(t *testing.T) {
	ctx := context.Background()
	s, _ := newPluginFixture(t)
	src := func(version string) string {
		x := strings.Replace(testCalendarPlugin, "version: 1.0.0", "version: "+version, 1)
		return strings.Replace(x, "permissions:", "cards:\n  - name: one\n    file: one.html\npermissions:", 1)
	}
	versions := []struct{ version, html string }{
		{version: "1.0.0", html: "<b>old</b>"},
		{version: "1.1.0", html: "<b>new</b>"},
	}
	for _, entry := range versions {
		if _, err := s.InstallThirdParty(ctx, ThirdPartyInput{Source: src(entry.version), Files: map[string][]byte{"one.html": []byte(entry.html)}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range versions {
		tpl, ok, err := s.PluginTemplate(ctx, "test-calendar", entry.version, "one")
		if err != nil || !ok || tpl.HTML != entry.html {
			t.Fatalf("%s: %q %v %v", entry.version, tpl.HTML, ok, err)
		}
	}
	if _, ok, _ := s.PluginTemplate(ctx, "test-calendar", "9.9.9", "one"); ok {
		t.Fatal("an unknown version must not resolve")
	}
}
