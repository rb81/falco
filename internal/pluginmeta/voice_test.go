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
