// This file tests parsing and validation of untrusted plugin metadata.
package pluginmeta

import (
	"errors"
	"io"
	"strings"
	"testing"
)

const example = `id: openai-compatible
name: Compatible API
version: 1.0.0
adapter: inference
purpose: Chat with an endpoint.
permissions:
  helpers: [http, log]
  destinations:
    - from_setting: base_url
  raw_secrets: [api_key]
settings:
  - name: base_url
    label: Base URL
    type: url
    required: true
  - name: api_key
    label: API key
    type: secret
  - name: count
    label: Count
    type: integer
    min: 1
    max: 10
    default: 3
  - name: mode
    label: Mode
    type: enum
    options: [fast, slow]
  - name: enabled
    label: Enabled
    type: boolean
  - name: ratio
    label: Ratio
    type: number
  - name: title
    label: Title
    type: string
    min_length: 2
    max_length: 4
    pattern: '^[a-z]+$'
skill: |
  Use the endpoint carefully.
supports: [temperature, options]
capabilities: [tools, streaming]
options:
  - name: custom
    label: Custom option
    type: boolean
`

// plugin wraps YAML in the required comment without executing the following code.
func plugin(yaml string) string {
	return "/*\n---\n" + yaml + "---\n*/\nthrow new Error('not executed');"
}

// TestParse verifies valid metadata, including multiline skill text.
func TestParse(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(example)))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "openai-compatible" || m.Skill != "Use the endpoint carefully.\n" || len(m.Settings) != 7 {
		t.Fatalf("unexpected metadata: %#v", m)
	}
	if err := m.ValidateSettings(map[string]any{
		"base_url": "https://example.com/v1", "api_key": "private",
		"count": float64(3), "mode": "fast", "enabled": true, "ratio": 0.5, "title": "test",
	}); err != nil {
		t.Fatal(err)
	}
}

// TestRejectMetadata covers ambiguous YAML, undeclared fields and invalid permissions.
func TestRejectMetadata(t *testing.T) {
	tests := map[string]string{
		"unknown":             example + "surprise: true\n",
		"duplicate":           example + "id: another\n",
		"nested duplicate":    strings.Replace(example, "  helpers: [http, log]", "  helpers: [http]\n  helpers: [log]", 1),
		"unknown nested":      strings.Replace(example, "  helpers:", "  extra: true\n  helpers:", 1),
		"alias":               strings.Replace(example, "name: Compatible API", "name: &name Compatible API", 1),
		"merge":               strings.Replace(example, "  helpers:", "  <<: {}\n  helpers:", 1),
		"wrong type":          strings.Replace(example, "required: true", "required: 'true'", 1),
		"implicit coercion":   strings.Replace(example, "name: Compatible API", "name: 123", 1),
		"null":                strings.Replace(example, "name: Compatible API", "name: null", 1),
		"unknown helper":      strings.Replace(example, "[http, log]", "[http, filesystem]", 1),
		"duplicate helper":    strings.Replace(example, "[http, log]", "[http, http]", 1),
		"undeclared url":      strings.Replace(example, "from_setting: base_url", "from_setting: api_key", 1),
		"both destinations":   strings.Replace(example, "from_setting: base_url", "from_setting: base_url\n      url: ''", 1),
		"unsafe url syntax":   strings.Replace(example, "from_setting: base_url", "url: https://user:pass@example.com/", 1),
		"raw nonsecret":       strings.Replace(example, "raw_secrets: [api_key]", "raw_secrets: [base_url]", 1),
		"unbound secret":      strings.Replace(example, "raw_secrets: [api_key]", "raw_secrets: []", 1),
		"secret default":      strings.Replace(example, "type: secret", "type: secret\n    default: password", 1),
		"bad default":         strings.Replace(example, "default: 3", "default: 100", 1),
		"float integer":       strings.Replace(example, "default: 3", "default: 3.0", 1),
		"bad pattern":         strings.Replace(example, "'^[a-z]+$'", "'['", 1),
		"duplicate setting":   strings.Replace(example, "name: count", "name: api_key", 1),
		"duplicate enum":      strings.Replace(example, "[fast, slow]", "[fast, fast]", 1),
		"invalid rules":       strings.Replace(example, "min_length: 2", "min_length: 5", 1),
		"unknown adapter":     strings.Replace(example, "adapter: inference", "adapter: other", 1),
		"mcp inference field": strings.Replace(example, "adapter: inference", "adapter: mcp", 1),
		"api_key not secret":  strings.Replace(example, "type: secret", "type: string", 1),
		"base_url not url":    strings.Replace(example, "type: url", "type: string", 1),
		"unknown capability":  strings.Replace(example, "[tools, streaming]", "[tools, magic]", 1),
		"no options support":  strings.Replace(example, "[temperature, options]", "[temperature]", 1),
		"bad semver":          strings.Replace(example, "version: 1.0.0", "version: 01.0.0", 1),
		"bad id":              strings.Replace(example, "id: openai-compatible", "id: Invalid", 1),
		"multiple documents":  example + "---\nid: other\n",
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(input))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestValidateSettings checks types, required fields and rule failures.
func TestValidateSettings(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(example)))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		values map[string]any
		valid  bool
	}{
		{"missing required", nil, false},
		{"valid defaults", map[string]any{"base_url": "https://example.com"}, true},
		{"unknown", map[string]any{"base_url": "https://example.com", "extra": true}, false},
		{"nil", map[string]any{"base_url": nil}, false},
		{"bad URL", map[string]any{"base_url": "file:///not-allowed"}, false},
		{"credentials URL", map[string]any{"base_url": "https://user:pass@example.com"}, false},
		{"integer fraction", map[string]any{"base_url": "https://example.com", "count": 1.5}, false},
		{"integer precision", map[string]any{"base_url": "https://example.com", "count": float64(9007199254740992)}, false},
		{"out of range", map[string]any{"base_url": "https://example.com", "count": 11}, false},
		{"bad enum", map[string]any{"base_url": "https://example.com", "mode": "other"}, false},
		{"bad boolean", map[string]any{"base_url": "https://example.com", "enabled": "true"}, false},
		{"bad pattern", map[string]any{"base_url": "https://example.com", "title": "a1"}, false},
		{"long value", map[string]any{"base_url": "https://example.com", "api_key": strings.Repeat("x", MaxFrontmatterBytes+1)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := m.ValidateSettings(tt.values)
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v, error=%v", tt.valid, err)
			}
		})
	}
}

// TestSecretBindings verifies secret injection declarations and their cross-references.
func TestSecretBindings(t *testing.T) {
	binding := `  raw_secrets: []
  secret_bindings:
    - setting: api_key
      destination:
        from_setting: base_url
      header: Authorization`
	input := strings.Replace(example, "  raw_secrets: [api_key]", binding, 1)
	if _, err := Parse(strings.NewReader(plugin(input))); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(input, "header: Authorization", "header: 'Bad Header'", 1),
		strings.Replace(input, "header: Authorization", "header: \"Authorization\\nOther: x\"", 1),
		strings.Replace(input, "setting: api_key", "setting: base_url", 1),
		strings.Replace(input, "        from_setting: base_url", "        url: https://other.example", 1),
		input + "unexpected: true\n",
	} {
		if _, err := Parse(strings.NewReader(plugin(invalid))); err == nil {
			t.Fatal("expected invalid binding to fail")
		}
	}
}

// TestMCP checks that MCP metadata is accepted without inference fields.
func TestMCP(t *testing.T) {
	input := `id: mcp
name: MCP
version: 1.0.0
adapter: mcp
purpose: Connect to a server.
permissions:
  helpers: [http]
  destinations:
    - url: https://example.com/mcp
`
	if _, err := Parse(strings.NewReader(plugin(input))); err != nil {
		t.Fatal(err)
	}
}

// TestHeaderBindings checks that a header binding names a declared string
// setting and a declared destination, and that anything else is refused.
func TestHeaderBindings(t *testing.T) {
	base := `id: mcp
name: MCP
version: 1.0.0
adapter: mcp
purpose: Connect to a server.
permissions:
  helpers: [http]
  destinations:
    - from_setting: server_url
  header_bindings:
    - from_setting: mcp_headers
      destination:
        from_setting: server_url
settings:
  - name: server_url
    label: Server URL
    type: url
    required: true
  - name: mcp_headers
    label: Custom headers
    type: string
`
	if _, err := Parse(strings.NewReader(plugin(base))); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(base, "from_setting: mcp_headers", "from_setting: server_url", 1),                                        // not a string setting
		strings.Replace(base, "from_setting: mcp_headers", "from_setting: missing", 1),                                           // undeclared setting
		strings.Replace(base, "        from_setting: server_url\nsettings:", "        url: https://other.example\nsettings:", 1), // undeclared destination
		strings.Replace(base, "type: string", "type: secret", 1),                                                                 // wrong setting type
	} {
		if _, err := Parse(strings.NewReader(plugin(invalid))); err == nil {
			t.Fatal("expected invalid header binding to fail")
		}
	}
}

// errorReader simulates an input stream failure.
type errorReader struct{}

// Read fails so the parser's read error handling can be checked.
func (errorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

// TestBoundaries verifies input size, comment framing and I/O errors.
func TestBoundaries(t *testing.T) {
	inputs := []io.Reader{
		nil,
		errorReader{},
		strings.NewReader("const x = 1;"),
		strings.NewReader("/*\n---\nid: x\n"),
		strings.NewReader(plugin(example) + strings.Repeat("x", MaxPluginBytes)),
		strings.NewReader(plugin("name: " + strings.Repeat("x", MaxFrontmatterBytes) + "\n")),
		strings.NewReader(plugin(example) + "\xff"),
	}
	for _, input := range inputs {
		if _, err := Parse(input); err == nil {
			t.Fatal("expected boundary error")
		}
	}
	if _, err := Parse(strings.NewReader(strings.ReplaceAll(plugin(example), "\n", "\r\n"))); err != nil {
		t.Fatalf("CRLF should work: %v", err)
	}
}

// TestPresets checks that presets may fill declared non-secret settings only.
func TestPresets(t *testing.T) {
	good := example + "presets:\n  - id: one\n    label: One\n    settings: { base_url: 'https://example.com/v1' }\n"
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil || len(m.Presets) != 1 || m.Presets[0].Settings["base_url"] != "https://example.com/v1" {
		t.Fatalf("good preset rejected: %v %#v", err, m.Presets)
	}
	bad := map[string]string{
		"secret setting":  "presets:\n  - id: one\n    label: One\n    settings: { api_key: x }\n",
		"unknown setting": "presets:\n  - id: one\n    label: One\n    settings: { nope: x }\n",
		"invalid value":   "presets:\n  - id: one\n    label: One\n    settings: { base_url: 'ftp://x' }\n",
		"duplicate id":    "presets:\n  - { id: one, label: One }\n  - { id: one, label: Two }\n",
		"no label":        "presets:\n  - { id: one }\n",
	}
	for name, extra := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(example + extra))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestUpgradeRules checks that upgrade rules are validated when parsed and
// that Migrate applies only the steps newer than the saved version.
func TestUpgradeRules(t *testing.T) {
	good := example + "upgrades:\n  - version: 0.9.0\n    set: { mode: fast }\n" +
		"  - version: 1.0.0\n    rename: { old_title: title }\n    set: { count: \"5\" }\n    remove: [legacy]\n"
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil {
		t.Fatal(err)
	}
	// From 0.8.0 both steps run; an existing count is kept, a missing mode is filled.
	got := m.Migrate("0.8.0", map[string]any{"old_title": "abc", "legacy": true, "count": 2})
	if got["title"] != "abc" || got["count"] != 2 || got["mode"] != "fast" || got["legacy"] != nil || got["old_title"] != nil {
		t.Fatalf("migrate from 0.8.0: %#v", got)
	}
	// From 0.9.0 only the 1.0.0 step runs, so mode stays unset.
	if got := m.Migrate("0.9.0", map[string]any{}); got["mode"] != nil || got["count"] != int64(5) {
		t.Fatalf("migrate from 0.9.0: %#v", got)
	}
	bad := map[string]string{
		"newer than plugin": "upgrades:\n  - { version: 2.0.0, remove: [x] }\n",
		"out of order":      "upgrades:\n  - { version: 0.9.0, remove: [x] }\n  - { version: 0.8.0, remove: [y] }\n",
		"secret target":     "upgrades:\n  - { version: 0.9.0, set: { api_key: x } }\n",
		"unknown target":    "upgrades:\n  - { version: 0.9.0, rename: { a: nope } }\n",
		"name used twice":   "upgrades:\n  - { version: 0.9.0, rename: { a: title }, remove: [a] }\n",
		"value off type":    "upgrades:\n  - { version: 0.9.0, set: { enabled: maybe } }\n",
		"bad version":       "upgrades:\n  - { version: one, remove: [x] }\n",
	}
	for name, extra := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(example + extra))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestCompareVersionsAndAdditions checks version order and the plain-language
// permission difference.
func TestCompareVersionsAndAdditions(t *testing.T) {
	order := []string{"1.0.0-alpha", "1.0.0", "1.2.0", "1.10.0", "2.0.0"}
	for i := 1; i < len(order); i++ {
		if CompareVersions(order[i-1], order[i]) != -1 || CompareVersions(order[i], order[i-1]) != 1 {
			t.Fatalf("%s should sort before %s", order[i-1], order[i])
		}
	}
	url := "https://example.com/list"
	old := Permissions{Helpers: []string{"http"}}
	next := Permissions{Helpers: []string{"http", "log"}, Destinations: []Destination{{URL: &url}}}
	adds := PermissionAdditions(old, next)
	if len(adds) != 2 || !strings.Contains(strings.Join(adds, "|"), url) {
		t.Fatalf("additions: %v", adds)
	}
	if got := PermissionAdditions(next, old); len(got) != 0 {
		t.Fatalf("narrower permissions reported as additions: %v", got)
	}
}

// TestProvenance checks the optional author, repo, published and licence fields.
func TestProvenance(t *testing.T) {
	good := example + "author: Example Maker\nauthor_url: https://github.com/example\nrepo: https://github.com/example/plugin\npublished: \"2026-01-31\"\nlicence: MIT\n"
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil || m.Author != "Example Maker" || m.AuthorURL != "https://github.com/example" || m.Repo != "https://github.com/example/plugin" || m.Published != "2026-01-31" || m.Licence != "MIT" {
		t.Fatalf("got %+v, %v", m, err)
	}
	for name, extra := range map[string]string{
		"http repo":        "repo: http://github.com/example/plugin\n",
		"repo credentials": "repo: https://user:pw@github.com/example/plugin\n",
		"repo fragment":    "repo: https://github.com/example/plugin#x\n",
		"bad date":         "published: \"31/01/2026\"\n",
		"impossible date":  "published: \"2026-02-31\"\n",
		"http author url":  "author_url: http://github.com/example\n",
		"long author":      "author: " + strings.Repeat("a", 101) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(example + extra))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestReadingAdapter checks the reading adapter's rules: it is recognized,
// its plugins may keep records, and they can never request network access of
// their own (the adapter fetches approved addresses, so a plugin with network
// helpers could read addresses the owner never approved).
func TestReadingAdapter(t *testing.T) {
	base := `id: web-scraper
name: Web scraper
version: 1.0.0
adapter: reading
purpose: Turn fetched pages into stored text.
permissions:
  helpers: [crypto]
records:
  pages:
    fields:
      text: {class: content, type: string}
`
	m, err := Parse(strings.NewReader(plugin(base)))
	if err != nil {
		t.Fatal(err)
	}
	if !RecordsAllowed(m.Adapter) {
		t.Fatal("reading plugins should be allowed to keep records")
	}
	if len(AccessLevels(m.Adapter)) == 0 || DefaultAccess(m.Adapter) == "" {
		t.Fatal("reading needs an access level so record search can check reading")
	}
	for _, invalid := range []string{
		strings.Replace(base, "helpers: [crypto]", "helpers: [http]", 1),                                                    // network helper
		strings.Replace(base, "helpers: [crypto]", "helpers: [crypto, tcp]", 1),                                             // socket helper
		strings.Replace(base, "helpers: [crypto]", "helpers: [crypto]\n  destinations:\n    - url: https://example.com", 1), // own destinations
		strings.Replace(base, "helpers: [crypto]", "helpers: [crypto]\n  raw_secrets: [key]", 1) +
			"settings:\n  - name: key\n    label: Key\n    type: secret\n", // raw secret
	} {
		if _, err := Parse(strings.NewReader(plugin(invalid))); err == nil {
			t.Fatalf("expected reading plugin to be refused: %q", invalid)
		}
	}
}

// TestFeaturePluginDeclaration checks the instances: false declaration: it
// parses, marks the plugin as a feature plugin, and refuses a required
// setting without a default (the hidden instance could never be created).
func TestFeaturePluginDeclaration(t *testing.T) {
	base := `id: feature-x
name: Feature X
version: 1.0.0
adapter: reading
purpose: Test.
instances: false
permissions:
  helpers: [crypto]
`
	m, err := Parse(strings.NewReader(plugin(base)))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Feature() {
		t.Fatal("instances: false should mark a feature plugin")
	}
	plain, err := Parse(strings.NewReader(plugin(strings.Replace(base, "instances: false\n", "", 1))))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Feature() {
		t.Fatal("a plugin without the key is an account plugin")
	}
	// A required setting without a default has no way to be filled.
	required := base + "settings:\n  - name: token\n    label: Token\n    type: string\n    required: true\n"
	if _, err := Parse(strings.NewReader(plugin(required))); err == nil {
		t.Fatal("feature plugin with a required setting and no default should fail")
	}
	// With a default it is fine.
	withDefault := base + "settings:\n  - name: mode\n    label: Mode\n    type: string\n    required: true\n    default: \"auto\"\n"
	if _, err := Parse(strings.NewReader(plugin(withDefault))); err != nil {
		t.Fatalf("feature plugin with a defaulted setting: %v", err)
	}
}

// TestDeclarationAdditions checks that every capability declaration a new
// version adds or changes is reported, and that removals are not.
func TestDeclarationAdditions(t *testing.T) {
	base := Metadata{Adapter: "channel"}
	inboundRO := Metadata{Adapter: "channel", Inbound: &Inbound{ReceiveOnly: true}}
	cases := []struct {
		name    string
		old     Metadata
		next    Metadata
		want    string
		notWant bool
	}{
		{name: "unchanged", old: base, next: base, notWant: true},
		{name: "inbound added", old: base, next: Metadata{Adapter: "channel", Inbound: &Inbound{Scale: []string{"malicious"}}}, want: "receive incoming messages"},
		{name: "inbound changed", old: inboundRO, next: Metadata{Adapter: "channel", Inbound: &Inbound{ReceiveOnly: false}}, want: "receive incoming messages"},
		{name: "inbound removed", old: inboundRO, next: base, notWant: true},
		{name: "action added", old: base, next: Metadata{Adapter: "channel", Actions: []Action{{Name: "send", Class: "write"}}}, want: "use the send tool"},
		{name: "action changed", old: Metadata{Adapter: "channel", Actions: []Action{{Name: "send", Class: "read"}}}, next: Metadata{Adapter: "channel", Actions: []Action{{Name: "send", Class: "write"}}}, want: "change the send tool"},
		{name: "action removed", old: Metadata{Adapter: "channel", Actions: []Action{{Name: "send"}}}, next: base, notWant: true},
		{name: "replies added", old: base, next: Metadata{Adapter: "channel", Replies: true}, want: "send replies in a conversation"},
		{name: "identifier added", old: base, next: Metadata{Adapter: "channel", Identifiers: []string{"email"}}, want: "read the email contact identifiers"},
		{name: "identifier kept", old: Metadata{Adapter: "channel", Identifiers: []string{"email"}}, next: Metadata{Adapter: "channel", Identifiers: []string{"email"}}, notWant: true},
		{name: "sender setting added", old: base, next: Metadata{Adapter: "channel", SenderSetting: "from"}, want: "send from the address in the setting from"},
		{name: "reference models added", old: Metadata{Adapter: "inference"}, next: Metadata{Adapter: "inference", ReferenceModels: true}, want: "fetch a public model list"},
		{name: "card added", old: base, next: Metadata{Adapter: "channel", Cards: []CardTemplate{{Name: "agenda", File: "agenda.html"}}}, want: "show a new card agenda"},
		{name: "card kept", old: Metadata{Adapter: "channel", Cards: []CardTemplate{{Name: "agenda", File: "agenda.html"}}}, next: Metadata{Adapter: "channel", Cards: []CardTemplate{{Name: "agenda", File: "agenda.html"}}}, notWant: true},
		{name: "voice disclosure changed", old: Metadata{Adapter: "voice", Voice: &Voice{Disclosure: VoiceDisclosure{Sends: "audio"}}}, next: Metadata{Adapter: "voice", Voice: &Voice{Disclosure: VoiceDisclosure{Sends: "video"}}}, want: "change the voice consent text"},
		{name: "voice disclosure kept", old: Metadata{Adapter: "voice", Voice: &Voice{Disclosure: VoiceDisclosure{Sends: "audio"}}}, next: Metadata{Adapter: "voice", Voice: &Voice{Disclosure: VoiceDisclosure{Sends: "audio"}}}, notWant: true},
	}
	for _, c := range cases {
		got := strings.Join(DeclarationAdditions(c.old, c.next), " | ")
		if c.notWant {
			if got != "" {
				t.Errorf("%s: unexpected additions %q", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: additions %q do not contain %q", c.name, got, c.want)
		}
	}
}

// TestCompareVersionsPrerelease checks the semver prerelease rules: the
// specification's own precedence chain, numeric identifiers comparing
// numerically (the old lexical compare got beta.11 wrong), numeric below
// alphanumeric, build metadata ignored, and numeric parts too large for an
// int still ordering correctly.
func TestCompareVersionsPrerelease(t *testing.T) {
	chain := []string{
		"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
	}
	for i := 1; i < len(chain); i++ {
		if CompareVersions(chain[i-1], chain[i]) != -1 || CompareVersions(chain[i], chain[i-1]) != 1 {
			t.Errorf("%s should sort before %s", chain[i-1], chain[i])
		}
	}
	if CompareVersions("1.0.0", "1.0.0+build.5") != 0 {
		t.Error("build metadata must be ignored")
	}
	if CompareVersions("1.0.0-alpha", "1.0.0-alpha+build") != 0 {
		t.Error("build metadata must be ignored on prereleases too")
	}
	// Numeric parts beyond int64 still order by magnitude, not overflow.
	big := "99999999999999999999"
	bigger := "100000000000000000000"
	if CompareVersions(big+".0.0", bigger+".0.0") != -1 {
		t.Error("huge major versions misordered")
	}
	if CompareVersions("1.0.0-"+big, "1.0.0-"+bigger) != -1 {
		t.Error("huge numeric prerelease identifiers misordered")
	}
	if CompareVersions("1.0.0-2", "1.0.0-10") != -1 {
		t.Error("numeric prerelease identifiers must compare numerically")
	}
}
