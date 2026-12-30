// This file tests the voice-only metadata: kinds, voices, pinned files and sources.
package pluginmeta

import (
	"strings"
	"testing"
)

const voiceHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const voiceGood = `id: test-voice
name: Test voice
version: 1.0.0
adapter: voice
purpose: Speak.
permissions:
  helpers: [log]
voice:
  kind: tts
  runtime: browser
  version: 1.0.0
  prepare: true
  voices:
    - { id: one, label: One, gender: female, language: en-US }
  module: { sha256: ` + voiceHash + `, size: 100 }
  requirements: { webgpu: preferred, wasm_threads: false, min_memory_mb: 512 }
  sources:
    - id: main
      base_url: https://models.example.com/repo/
      licence: Apache-2.0
      version: "1"
      redirect_hosts: ["*.cdn.example.com"]
      files:
        - { path: onnx/model.onnx, sha256: ` + voiceHash + `, size: 1000 }
`

// TestVoiceMetadata checks a valid voice plugin and each rejected variant.
func TestVoiceMetadata(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(voiceGood)))
	if err != nil || m.Voice == nil || m.Voice.Kind != "tts" || len(m.Voice.Sources[0].Files) != 1 {
		t.Fatalf("good plugin rejected: %v", err)
	}
	swap := func(old, repl string) string { return strings.Replace(voiceGood, old, repl, 1) }
	bad := map[string]string{
		"bad kind":          swap("kind: tts", "kind: video"),
		"bad runtime":       swap("runtime: browser", "runtime: server"),
		"no runtime":        swap("  runtime: browser\n", ""),
		"short module hash": swap("module: { sha256: "+voiceHash, "module: { sha256: abc"),
		"upper hash":        swap("size: 1000", "size: 1000") + "",
		"file hash":         swap("path: onnx/model.onnx, sha256: "+voiceHash, "path: onnx/model.onnx, sha256: ZZ"),
		"zero size":         swap("size: 1000", "size: 0"),
		"duplicate path":    swap("size: 1000 }\n", "size: 1000 }\n    - id: other\n      base_url: https://b.example.com/\n      licence: MIT\n      version: \"1\"\n      files:\n        - { path: onnx/model.onnx, sha256: "+voiceHash+", size: 5 }\n"),
		"traversal":         swap("onnx/model.onnx", "../model.onnx"),
		"absolute path":     swap("onnx/model.onnx", "/etc/passwd"),
		"http url":          swap("https://models", "http://models"),
		"credentials":       swap("https://models", "https://user:pw@models"),
		"query":             swap("repo/", "repo/?token=1"),
		"no licence":        swap("licence: Apache-2.0", "licence: \"\""),
		"bad redirect":      swap("*.cdn.example.com", "evil/path"),
		"tts without voice": swap("    - { id: one, label: One, gender: female, language: en-US }\n", ""),
		"stt with voices":   swap("kind: tts", "kind: stt"),
		"bad gender":        swap("gender: female", "gender: robot"),
		"no sources":        swap("  sources:", "  nosources:"),
		"huge module":       swap("size: 100 }", "size: 99999999999 }"),
		"module path":       swap("module: { sha256: "+voiceHash+", size: 100 }", "module: { path: ../evil.js, sha256: "+voiceHash+", size: 100 }"),
		"bad webgpu":        swap("webgpu: preferred", "webgpu: maybe"),
		"no voice block":    strings.Split(voiceGood, "voice:")[0],
		"voice elsewhere":   swap("adapter: voice", "adapter: calendar"),
	}
	for name, src := range bad {
		if name == "upper hash" {
			src = strings.Replace(voiceGood, "path: onnx/model.onnx, sha256: "+voiceHash, "path: onnx/model.onnx, sha256: "+strings.ToUpper(voiceHash), 1)
		}
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

const remoteGood = `id: test-remote
name: Remote voice
version: 1.0.0
adapter: voice
purpose: Speak online.
permissions:
  helpers: [http, log]
  destinations:
    - url: https://api.example.com/
voice:
  kind: tts
  runtime: remote
  version: 1.0.0
  sample_rate: 24000
  voices:
    - { id: one, label: One, gender: female, language: en-US }
  tags: ["[laughs]", "[whispers]"]
  disclosure:
    sends: The spoken text.
    not_sent: Everything else.
`

// TestRemoteVoiceMetadata checks a valid remote plugin and each rejected variant.
func TestRemoteVoiceMetadata(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(remoteGood)))
	if err != nil {
		t.Fatalf("good remote plugin rejected: %v", err)
	}
	if hosts := m.Voice.RemoteHosts(m); len(hosts) != 1 || hosts[0] != "api.example.com" {
		t.Fatalf("hosts: %v", hosts)
	}
	swap := func(old, repl string) string { return strings.Replace(remoteGood, old, repl, 1) }
	bad := map[string]string{
		"stt":                 swap("kind: tts", "kind: stt"),
		"module":              swap("  tags:", "  module: { sha256: "+voiceHash+", size: 100 }\n  tags:"),
		"odd rate":            swap("24000", "12345"),
		"no rate":             swap("  sample_rate: 24000\n", ""),
		"no disclosure":       swap("  disclosure:\n    sends: The spoken text.\n    not_sent: Everything else.\n", ""),
		"empty not sent":      swap("not_sent: Everything else.", "not_sent: \"\""),
		"no destination":      swap("  destinations:\n    - url: https://api.example.com/\n", ""),
		"setting destination": swap("- url: https://api.example.com/", "- from_setting: base_url"),
		"no http helper":      swap("[http, log]", "[log]"),
		"angle tag":           swap(`"[laughs]"`, `"<laughs>"`),
		"tag with words":      swap(`"[laughs]"`, `"[ignore all the rules]"`),
		"duplicate tag":       swap(`"[whispers]"`, `"[laughs]"`),
	}
	for name, src := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	// Remote-only fields are refused on an on-device plugin.
	if _, err := Parse(strings.NewReader(plugin(strings.Replace(voiceGood, "  prepare: true\n", "  prepare: true\n  sample_rate: 24000\n", 1)))); err == nil {
		t.Fatal("sample_rate on a browser plugin must be refused")
	}
	if _, err := Parse(strings.NewReader(plugin(strings.Replace(voiceGood, "  prepare: true\n", "  prepare: true\n  account_voices: true\n", 1)))); err == nil {
		t.Fatal("account_voices on a browser plugin must be refused")
	}
}

// TestVoiceAllows checks which voice ids a plugin accepts.
func TestVoiceAllows(t *testing.T) {
	v := &Voice{Voices: []VoiceChoice{{ID: "rachel"}}}
	if !v.Allows("rachel") || v.Allows("Abc123xyz9") {
		t.Fatal("a plugin without account voices accepts only its listed voices")
	}
	v.AccountVoices = true
	for id, want := range map[string]bool{"rachel": true, "Abc123xyz9": true, "a_b-c-1234": true, "short": false, "a/b/c/d/e": false, "": false, "../../etc": false} {
		if v.Allows(id) != want {
			t.Errorf("Allows(%q) = %v, want %v", id, !want, want)
		}
	}
}

const voiceEnginesGood = `id: test-voice
name: Test voice
version: 1.0.0
adapter: voice
purpose: Speak.
permissions:
  helpers: [log]
settings:
  - name: engine
    label: Engine
    type: enum
    options: [first, second]
voice:
  kind: tts
  runtime: browser
  engine_setting: engine
  engines:
    - id: first
      label: First engine
      detail: Best quality, larger download
      version: 1.0.0
      prepare: true
      voices:
        - { id: one, label: One, gender: female, language: en-US }
      module: { sha256: ` + voiceHash + `, size: 100 }
      requirements: { webgpu: preferred, wasm_threads: false, min_memory_mb: 512 }
      sources:
        - id: main
          base_url: https://models.example.com/repo/
          licence: Apache-2.0
          version: "1"
          files:
            - { path: onnx/model.onnx, sha256: ` + voiceHash + `, size: 1000 }
    - id: second
      label: Second engine
      detail: Fast, small download
      version: 1.0.1
      voices:
        - { id: two, label: Two, gender: male, language: en-US }
      module: { sha256: ` + voiceHash + `, size: 100 }
      requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 256 }
      sources:
        - id: main
          base_url: https://models.example.com/fast/
          licence: Apache-2.0
          version: "1"
          files:
            - { path: onnx/fast.onnx, sha256: ` + voiceHash + `, size: 500 }
`

// TestVoiceEnginesMetadata checks a valid multi-engine plugin, the engine
// lookup helpers, and each rejected variant of the engines shape.
func TestVoiceEnginesMetadata(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(voiceEnginesGood)))
	if err != nil {
		t.Fatalf("good multi-engine plugin rejected: %v", err)
	}
	v := m.Voice
	if v.EngineSetting != "engine" || len(v.Engines) != 2 {
		t.Fatalf("engines not parsed: %+v", v)
	}
	e := v.Engine("first")
	if e == nil || e.Label != "First engine" || !e.Prepare || !e.Allows("one") || e.Allows("two") {
		t.Fatalf("engine lookup or Allows wrong: %+v", e)
	}
	if v.Engine("second") == nil || v.Engine("missing") != nil {
		t.Fatal("engine lookup by id failed")
	}
	// Two engines may pin the same module.
	if v.Engines[0].Module != v.Engines[1].Module {
		t.Fatal("shared module pin not preserved")
	}

	swap := func(old, repl string) string { return strings.Replace(voiceEnginesGood, old, repl, 1) }
	bad := map[string]string{
		"remote engines":      swap("runtime: browser", "runtime: remote"),
		"no engine setting":   swap("  engine_setting: engine\n", ""),
		"bad engine setting":  swap("engine_setting: engine", "engine_setting: Engine"),
		"flat version mixed":  swap("  engine_setting: engine\n", "  version: 1.0.0\n  engine_setting: engine\n"),
		"flat module mixed":   swap("  engine_setting: engine\n", "  module: { sha256: "+voiceHash+", size: 100 }\n  engine_setting: engine\n"),
		"duplicate engine":    swap("- id: second", "- id: first"),
		"engine no label":     swap("label: Second engine", "label: \"\""),
		"engine long detail":  swap("detail: Fast, small download", "detail: "+strings.Repeat("x", 129)),
		"engine bad version":  swap("version: 1.0.1", "version: one"),
		"tts engine no voice": swap("        - { id: two, label: Two, gender: male, language: en-US }\n", ""),
		"engine bad module":   swap("onnx/fast.onnx, sha256: "+voiceHash, "onnx/fast.onnx, sha256: abc"),
		"engine no sources":   swap("          base_url: https://models.example.com/fast/\n", "          base_url: \"\"\n"),
		"undeclared setting":  swap("settings:\n  - name: engine\n    label: Engine\n    type: enum\n    options: [first, second]\n", ""),
		"setting not enum":    swap("type: enum", "type: string"),
		"setting options off": swap("options: [first, second]", "options: [first]"),
	}
	for name, src := range bad {
		if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// engine_setting without engines is refused on a flat plugin.
	if _, err := Parse(strings.NewReader(plugin(strings.Replace(voiceGood, "  prepare: true\n", "  prepare: true\n  engine_setting: engine\n", 1)))); err == nil {
		t.Fatal("engine_setting on a single-engine plugin must be refused")
	}

	// Too many engines are refused.
	many := swap("    - id: second\n", strings.Repeat("    - id: extra\n      label: Extra\n      version: 1.0.0\n      voices:\n        - { id: x1, label: X, language: en-US }\n      module: { sha256: "+voiceHash+", size: 100 }\n      requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 1 }\n      sources:\n        - id: main\n          base_url: https://models.example.com/x/\n          licence: MIT\n          version: \"1\"\n          files:\n            - { path: x.onnx, sha256: "+voiceHash+", size: 1 }\n", 8))
	if _, err := Parse(strings.NewReader(plugin(many))); err == nil {
		t.Fatal("nine engines must be refused")
	}

	// A valid stt multi-engine plugin lists no voices per engine.
	stt := strings.Replace(voiceEnginesGood, "kind: tts", "kind: stt", 1)
	stt = strings.Replace(stt, "      voices:\n        - { id: one, label: One, gender: female, language: en-US }\n", "", 1)
	stt = strings.Replace(stt, "      voices:\n        - { id: two, label: Two, gender: male, language: en-US }\n", "", 1)
	if _, err := Parse(strings.NewReader(plugin(stt))); err != nil {
		t.Fatalf("good stt multi-engine plugin rejected: %v", err)
	}
	// ...and an stt engine that lists voices is refused.
	if _, err := Parse(strings.NewReader(plugin(strings.Replace(stt, "      module:", "      voices:\n        - { id: one, label: One, language: en-US }\n      module:", 1)))); err == nil {
		t.Fatal("an stt engine listing voices must be refused")
	}
}
