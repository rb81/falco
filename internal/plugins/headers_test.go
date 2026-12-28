// These tests cover the custom-header entries of an instance: their
// validation, the secret storage behind them and the runtime bindings
// RuntimeConfig derives from them.
package plugins

import (
	"context"
	"strings"
	"testing"
)

func TestParseHeaderEntries(t *testing.T) {
	entries, err := ParseHeaderEntries(`[{"header":"x-team","value":"blue"},{"header":"authorization","secret":"input_pat","prefix":"Bearer ","suffix":"","label":"Token"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Value != "blue" || entries[1].Secret != "input_pat" || entries[1].Prefix != "Bearer " || entries[1].Label != "Token" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	if e, err := ParseHeaderEntries(""); err != nil || e != nil {
		t.Fatalf("empty input should give no entries, got %v, %v", e, err)
	}
	if e, err := ParseHeaderEntries("[]"); err != nil || len(e) != 0 {
		t.Fatalf("empty list should give no entries, got %v, %v", e, err)
	}
	many := "["
	for i := 0; i < 40; i++ {
		if i > 0 {
			many += ","
		}
		many += `{"header":"x-a","value":"v"}`
	}
	many += "]"
	cases := []struct{ name, raw, want string }{
		{"not json", "{", "not valid JSON"},
		{"bad header name", `[{"header":"bad header","value":"x"}]`, "invalid name"},
		{"duplicate ignoring case", `[{"header":"X-A","value":"1"},{"header":"x-a","value":"2"}]`, "duplicate"},
		{"crlf in value", "[{\"header\":\"x-a\",\"value\":\"a\\r\\nb\"}]", "invalid characters"},
		{"crlf in prefix", "[{\"header\":\"x-a\",\"secret\":\"input_x\",\"prefix\":\"a\\nb\"}]", "invalid characters"},
		{"bad secret name", `[{"header":"x-a","secret":"Input_X"}]`, "invalid secret reference"},
		{"secret and value", `[{"header":"x-a","value":"v","secret":"input_x"}]`, "invalid secret reference"},
		{"neither value nor secret", `[{"header":"x-a"}]`, "neither a value nor a secret"},
		{"too many", many, "too many custom headers"},
		{"too large", `[{"header":"x-a","value":"` + strings.Repeat("v", 9000) + `"}]`, "too large"},
		{"long label", `[{"header":"x-a","secret":"input_x","label":"` + strings.Repeat("l", 300) + `"}]`, "too long a label"},
	}
	for _, c := range cases {
		if _, err := ParseHeaderEntries(c.raw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: expected error containing %q, got %v", c.name, c.want, err)
		}
	}
}

func TestValidSecretName(t *testing.T) {
	for _, ok := range []string{"input_pat", "input_github_mcp_pat", "a"} {
		if !ValidSecretName(ok) {
			t.Errorf("%q should be a valid secret name", ok)
		}
	}
	for _, bad := range []string{"", "Input_x", "1x", "a-b", "a b", "x\"y", strings.Repeat("a", 65)} {
		if ValidSecretName(bad) {
			t.Errorf("%q should not be a valid secret name", bad)
		}
	}
}

// testHeaderPlugin is a plugin whose instances can carry custom headers
// through a header binding, the way the bundled mcp plugin declares it.
const testHeaderPlugin = `/*
---
id: header-test
name: Header test
version: 1.0.0
adapter: mcp
purpose: Test custom headers.
permissions:
  helpers: [http]
  destinations:
    - from_setting: server_url
  header_bindings:
    - from_setting: mcp_headers
      destination:
        from_setting: server_url
  raw_secrets: []
settings:
  - name: server_url
    label: Server URL
    type: url
    required: true
  - name: mcp_headers
    label: Custom headers
    type: string
skill: |
  Test skill.
---
*/
export default { async list_tools(req) { return { tools: [] }; } };
`

// TestHeaderBindingsAndSecrets checks that a stored configuration derives
// runtime secret bindings, that its secrets store and clear through
// SetInstanceSecrets, and that invalid stored data fails closed.
func TestHeaderBindingsAndSecrets(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	p, err := store.InstallBuiltIn(ctx, testHeaderPlugin)
	if err != nil {
		t.Fatal(err)
	}
	headers := `[{"header":"authorization","secret":"input_pat","prefix":"Bearer ","label":"Token"},{"header":"x-team","value":"blue"}]`
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "h1", PluginID: p.ID, PluginVersion: p.Version, Name: "H", Enabled: true, Deletable: true,
		Settings:           map[string]any{"server_url": "https://example.com/mcp", "mcp_headers": headers},
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetInstanceSecrets(ctx, "h1", map[string]string{"input_pat": "sekret"}, nil); err != nil {
		t.Fatal(err)
	}
	call, jsSettings, err := store.RuntimeConfig(ctx, "h1")
	if err != nil {
		t.Fatal(err)
	}
	// Only the secret-carrying entry becomes a binding, to the declared
	// destination; the plain entry needs none.
	if len(call.Permissions.SecretBindings) != 1 {
		t.Fatalf("expected one secret binding, got %+v", call.Permissions.SecretBindings)
	}
	b := call.Permissions.SecretBindings[0]
	if b.Setting != "input_pat" || b.Header != "authorization" || b.Hostname != "example.com" || b.Port != 443 || b.Scheme != "https" {
		t.Fatalf("unexpected binding: %+v", b)
	}
	if call.Secrets["input_pat"] != "sekret" {
		t.Fatalf("secret not loaded into the call: %+v", call.Secrets)
	}
	// The plugin's settings carry the header shapes but never the value.
	if _, ok := jsSettings["mcp_headers"].(string); !ok {
		t.Fatalf("mcp_headers missing from plugin settings: %+v", jsSettings)
	}
	for k, v := range jsSettings {
		if strings.Contains(strval(v), "sekret") {
			t.Fatalf("secret value leaked into plugin setting %q", k)
		}
	}
	// A stored configuration that no longer parses fails the call closed.
	if _, err := store.UpdateSettings(ctx, "h1", map[string]any{"server_url": "https://example.com/mcp", "mcp_headers": "{bad"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RuntimeConfig(ctx, "h1"); err == nil {
		t.Fatal("expected RuntimeConfig to fail on invalid stored headers")
	}
	// Restore valid headers, then clear the secret: the binding remains but
	// the value is gone, so the runtime refuses to inject it.
	if _, err := store.UpdateSettings(ctx, "h1", map[string]any{"server_url": "https://example.com/mcp", "mcp_headers": headers}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.SetInstanceSecrets(ctx, "h1", nil, []string{"input_pat"}); err != nil {
		t.Fatal(err)
	}
	call, _, err = store.RuntimeConfig(ctx, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := call.Secrets["input_pat"]; ok {
		t.Fatal("cleared secret still present in the call")
	}
	// Bad secret names are refused before anything is stored.
	if err := store.SetInstanceSecrets(ctx, "h1", map[string]string{"Bad Name": "x"}, nil); err == nil {
		t.Fatal("expected invalid secret name to be refused")
	}
	if err := store.SetInstanceSecrets(ctx, "h1", nil, []string{"nope!"}); err == nil {
		t.Fatal("expected invalid cleared name to be refused")
	}
}

// strval renders a setting value for the leak check.
func strval(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
