// This file tests reading, reviewing and staging plugin packages, including
// hostile zips and plugin code written to look harmless.
package pluginpkg

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"falco/internal/pluginmeta"
)

// header is a valid plugin header; tests add or replace lines of it.
const header = `id: mine
name: My plugin
version: 1.0.0
adapter: inference
purpose: Talk to a service.
author: Example Maker
repo: https://github.com/example/mine
published: "2026-01-31"
licence: MIT
permissions:
  helpers: [http, log]
  destinations:
    - url: https://api.example.com/
  secret_bindings:
    - setting: api_key
      destination:
        url: https://api.example.com/
      header: Authorization
settings:
  - name: api_key
    label: API key
    type: secret
`

// source wraps a header and code the way a plugin file is laid out.
func source(head, code string) string { return "/*\n---\n" + head + "---\n*/\n" + code }

// makeZip builds a zip from name/content pairs in order.
func makeZip(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		w, err := zw.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(files[i+1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// open opens a one-file package with the given header and code.
func open(t *testing.T, head, code string) *Package {
	t.Helper()
	p, err := Open(makeZip(t, "plugin.js", source(head, code)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestOpen checks the accepted layouts and every refusal.
func TestOpen(t *testing.T) {
	src := source(header, "export async function run() {}")
	good := map[string][]string{
		"flat":          {"plugin.js", src},
		"folder":        {"mine/", "", "mine/plugin.js", src, "mine/module.js", "x"},
		"macos junk":    {"plugin.js", src, "__MACOSX/._plugin.js", "junk", ".DS_Store", "junk"},
		"with a module": {"plugin.js", src, "module.js", "export {}"},
	}
	for name, f := range good {
		if _, err := Open(makeZip(t, f...)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bomb := strings.Repeat("a", 5<<20)
	badZips := map[string][]byte{
		"not a zip":         []byte("hello"),
		"empty":             makeZip(t),
		"no plugin":         makeZip(t, "module.js", "x"),
		"extra file":        makeZip(t, "plugin.js", src, "README.md", "x"),
		"nested":            makeZip(t, "a/b/plugin.js", src),
		"two folders":       makeZip(t, "a/plugin.js", src, "b/module.js", "x"),
		"top and folder":    makeZip(t, "plugin.js", src, "a/module.js", "x"),
		"traversal":         makeZip(t, "../plugin.js", src),
		"absolute":          makeZip(t, "/plugin.js", src),
		"backslash":         makeZip(t, `..\plugin.js`, src),
		"duplicate":         makeZip(t, "plugin.js", src, "plugin.js", src),
		"binary":            makeZip(t, "plugin.js", "\x00"+src),
		"bad metadata":      makeZip(t, "plugin.js", source("id: Bad\n", "")),
		"huge plugin":       makeZip(t, "plugin.js", src+bomb),
		"huge module":       makeZip(t, "plugin.js", src, "module.js", strings.Repeat("a", 5<<20)),
		"too many entries":  manyEntries(t, src),
		"no front matter":   makeZip(t, "plugin.js", "export {}"),
		"oversized archive": append(makeZip(t, "plugin.js", src), make([]byte, MaxZipBytes)...),
	}
	for name, z := range badZips {
		if _, err := Open(z); !errors.Is(err, ErrPackage) {
			t.Errorf("%s: got %v, want ErrPackage", name, err)
		}
	}
}

// manyEntries builds a zip with more entries than a package may have.
func manyEntries(t *testing.T, src string) []byte {
	files := []string{"plugin.js", src}
	for i := 0; i < maxEntries; i++ {
		files = append(files, fmt.Sprintf("f%d.txt", i), "x")
	}
	return makeZip(t, files...)
}

// inspect reviews a package with no installed plugins and loaders that accept everything.
func inspect(t *testing.T, p *Package, mod func(*Env)) *Review {
	t.Helper()
	env := Env{Load: func(context.Context, string) error { return nil },
		LoadModule: func(context.Context, string, string) error { return nil },
		Lookup:     func(context.Context, string) (Existing, error) { return Existing{}, nil },
		Now:        time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	if mod != nil {
		mod(&env)
	}
	r, err := Inspect(context.Background(), p, env)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// has reports whether a review has a finding of the severity containing text.
func has(r *Review, sev, text string) bool {
	for _, f := range r.Findings {
		if f.Severity == sev && strings.Contains(f.Text, text) {
			return true
		}
	}
	return false
}

// TestInspectCleanPlugin checks a well-formed plugin is allowed and its rows read well.
func TestInspectCleanPlugin(t *testing.T) {
	r := inspect(t, open(t, header, "export async function run() { return 1 }"), nil)
	if r.Blocked {
		t.Fatalf("blocked: %+v", r.Findings)
	}
	if r.Author != "Example Maker" || r.Digest == "" || len(r.Files) != 1 {
		t.Fatalf("review: %+v", r)
	}
	var kinds []string
	for _, row := range r.Permissions {
		kinds = append(kinds, row.Kind+":"+row.Risk)
	}
	if got := strings.Join(kinds, ","); got != "network:low,secret:low,helper:low" {
		t.Fatalf("rows: %s", got)
	}
}

// TestInspectAttachmentAuthority discloses file-sending power before installation.
func TestInspectAttachmentAuthority(t *testing.T) {
	head := strings.Replace(header, "adapter: inference", "adapter: channel\nidentifiers: [email]\nattachments: true", 1)
	review := inspect(t, open(t, head, "export default { async send() { return {provider_ref: 'sent'}; } }"), nil)
	if review.Blocked {
		t.Fatalf("channel review was blocked: %+v", review.Findings)
	}
	for _, row := range review.Permissions {
		if row.Kind == "attachments" && row.Risk == "high" && strings.Contains(row.Detail, "without another confirmation") {
			return
		}
	}
	t.Fatalf("file-sending authority was not disclosed: %+v", review.Permissions)
}

// TestInspectMetadataRules checks required provenance and the other metadata policy.
func TestInspectMetadataRules(t *testing.T) {
	cases := map[string]struct{ head, text string }{
		"no author":     {strings.Replace(header, "author: Example Maker\n", "", 1), "who made"},
		"no date":       {strings.Replace(header, "published: \"2026-01-31\"\n", "", 1), "publishing date"},
		"http":          {strings.ReplaceAll(header, "https://api.example.com/", "http://api.example.com/"), "https is required"},
		"localhost":     {strings.ReplaceAll(header, "api.example.com", "localhost"), "local network"},
		"internal name": {strings.ReplaceAll(header, "api.example.com", "db.corp.internal"), "local network"},
		"raw ip":        {strings.ReplaceAll(header, "api.example.com", "169.254.169.254"), "raw IP"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p, err := Open(makeZip(t, "plugin.js", source(c.head, "")))
			if err != nil {
				t.Fatal(err)
			}
			r := inspect(t, p, nil)
			if !r.Blocked || !has(r, Block, c.text) {
				t.Fatalf("want a block mentioning %q: %+v", c.text, r.Findings)
			}
		})
	}
	future := strings.Replace(header, "2026-01-31", "2027-01-31", 1)
	if r := inspect(t, open(t, future, ""), nil); r.Blocked || !has(r, Warn, "future") {
		t.Fatalf("future date: %+v", r.Findings)
	}
	raw := strings.Replace(header, "settings:", "  raw_secrets: [api_key]\nsettings:", 1)
	raw = strings.Replace(raw, "  secret_bindings:\n    - setting: api_key\n      destination:\n        url: https://api.example.com/\n      header: Authorization\n", "", 1)
	r := inspect(t, open(t, raw, ""), nil)
	var high bool
	for _, row := range r.Permissions {
		high = high || row.Kind == "raw_secret" && row.Risk == "high"
	}
	if !high {
		t.Fatalf("a raw secret must be marked high risk: %+v", r.Permissions)
	}
}

// TestInspectInstalled checks the rules against what is already installed.
func TestInspectInstalled(t *testing.T) {
	p := open(t, header, "")
	look := func(e Existing) func(*Env) {
		return func(env *Env) {
			env.Lookup = func(context.Context, string) (Existing, error) { return e, nil }
		}
	}
	cases := map[string]struct {
		e       Existing
		blocked bool
		text    string
	}{
		"official":  {Existing{Found: true, Official: true, Version: "0.1.0"}, true, "official"},
		"same":      {Existing{Found: true, Version: "1.0.0", Digest: p.Digest}, true, "already installed"},
		"same ver":  {Existing{Found: true, Version: "1.0.0"}, true, "different code"},
		"older":     {Existing{Found: true, Version: "2.0.0"}, true, "older"},
		"update":    {Existing{Found: true, Version: "0.9.0"}, false, "updates"},
		"not found": {Existing{}, false, ""},
	}
	for name, c := range cases {
		r := inspect(t, p, look(c.e))
		if r.Blocked != c.blocked || c.text != "" && !has(r, Block, c.text) && !has(r, Info, c.text) {
			t.Errorf("%s: blocked=%v findings=%+v", name, r.Blocked, r.Findings)
		}
	}
	r := inspect(t, p, look(Existing{Found: true, Version: "0.9.0"}))
	if r.Replaces != "0.9.0" {
		t.Fatalf("replaces: %q", r.Replaces)
	}
}

// TestInspectLoadFailure checks that code that does not load is blocked.
func TestInspectLoadFailure(t *testing.T) {
	r := inspect(t, open(t, header, "export const = ;"), func(e *Env) {
		e.Load = func(context.Context, string) error {
			return errors.New("pluginrt: the plugin does not load: SyntaxError: unexpected token")
		}
	})
	if !r.Blocked || !has(r, Block, "SyntaxError") {
		t.Fatalf("%+v", r.Findings)
	}
}

// voiceHeader is a browser voice plugin pinning module.
func voiceHeader(module string) string {
	sum := sha256.Sum256([]byte(module))
	return fmt.Sprintf(`id: voice
name: Voice
version: 1.0.0
adapter: voice
purpose: Speak.
author: Maker
published: "2026-01-31"
permissions:
  helpers: [log]
voice:
  kind: tts
  runtime: browser
  version: 1.0.0
  voices:
    - { id: one, label: One, gender: female, language: en-US }
  module: { sha256: %x, size: %d }
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 512 }
  sources:
    - id: hub
      base_url: https://models.example.com/v1/
      licence: MIT
      version: "1"
      files:
        - { path: model.bin, sha256: %x, size: 10 }
`, sum, len(module), sum)
}

// TestInspectVoiceModule checks the module pin and where a module is allowed.
func TestInspectVoiceModule(t *testing.T) {
	mod := "export const x = 1;"
	zipWith := func(head string, module bool) *Package {
		files := []string{"plugin.js", source(head, "")}
		if module {
			files = append(files, "module.js", mod)
		}
		p, err := Open(makeZip(t, files...))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if r := inspect(t, zipWith(voiceHeader(mod), true), nil); r.Blocked {
		t.Fatalf("a matching module must pass: %+v", r.Findings)
	}
	if r := inspect(t, zipWith(voiceHeader(mod), false), nil); !has(r, Block, "needs a module.js") {
		t.Fatalf("missing module: %+v", r.Findings)
	}
	if r := inspect(t, zipWith(voiceHeader("export const x = 2;"), true), nil); !has(r, Block, "does not match") {
		t.Fatalf("pin mismatch: %+v", r.Findings)
	}
	if r := inspect(t, zipWith(header, true), nil); !has(r, Block, "Only a browser voice plugin") {
		t.Fatalf("module on a non-voice plugin: %+v", r.Findings)
	}
	r := inspect(t, zipWith(voiceHeader(mod), true), nil)
	var download bool
	for _, row := range r.Permissions {
		download = download || row.Kind == "download" && strings.Contains(row.Detail, "models.example.com")
	}
	if !download {
		t.Fatalf("the download host must be listed: %+v", r.Permissions)
	}
}

// TestInspectVoiceModuleLoadCheck checks that Inspect load-checks a module the
// way the voice frame loads it: with the module's code and the kind its
// metadata declares, and that a failure becomes a warning naming the module
// file, not a block.
func TestInspectVoiceModuleLoadCheck(t *testing.T) {
	mod := "export const x = 1;"
	pkg := func() *Package {
		p, err := Open(makeZip(t, "plugin.js", source(voiceHeader(mod), ""), "module.js", mod))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	var gotCode, gotKind string
	r := inspect(t, pkg(), func(e *Env) {
		e.LoadModule = func(_ context.Context, code, kind string) error {
			gotCode, gotKind = code, kind
			return nil
		}
	})
	if r.Blocked {
		t.Fatalf("unexpected block: %+v", r.Findings)
	}
	if gotCode != mod || gotKind != "tts" {
		t.Fatalf("LoadModule got code %q, kind %q; want the module and %q", gotCode, gotKind, "tts")
	}
	r = inspect(t, pkg(), func(e *Env) {
		e.LoadModule = func(context.Context, string, string) error {
			return errors.New("pluginrt: the plugin does not load: the module never called FalcoVoice.register")
		}
	})
	if r.Blocked {
		t.Fatalf("a load warning must not block: %+v", r.Findings)
	}
	if !has(r, Warn, "module.js does not load as a voice module: the module never called FalcoVoice.register") {
		t.Fatalf("missing load warning: %+v", r.Findings)
	}
}

// TestScanFindsDangerousCode checks each blocking pattern and its warnings.
func TestScanFindsDangerousCode(t *testing.T) {
	blocks := map[string]string{
		"eval":          `eval("1")`,
		"Function":      `const f = new Function("return 1")`,
		"Function()":    `Function("x")()`,
		"dynamic":       `await import("https://x.example/a.js")`,
		"static":        "import x from 'y';\n",
		"wasm":          `WebAssembly.instantiate(b)`,
		"constructor":   `(() => {}).constructor.constructor("return 1")`,
		"in a template": "`${eval('1')}`",
		"after regex":   `const r = /a/; eval("1")`,
	}
	for name, code := range blocks {
		if f := ScanSource(code, "", nil); len(f) == 0 || f[0].Severity != Block {
			t.Errorf("%s: want a block, got %+v", name, f)
		}
	}
	warns := map[string]string{
		"fetch":    `fetch("x")`,
		"global":   `globalThis.x = 1`,
		"proto":    `a.__proto__ = {}`,
		"atob":     `atob("AAAA")`,
		"blob":     `const s = "` + strings.Repeat("QUJD", 80) + `"`,
		"escapes":  `const s = "` + strings.Repeat(`\x41`, 25) + `"`,
		"indirect": `const k = "constructor"`,
		"host":     `const u = "https://evil.example.org/x"`,
	}
	for name, code := range warns {
		f := ScanSource(code, "", nil)
		if len(f) == 0 || f[0].Severity != Warn {
			t.Errorf("%s: want a warning, got %+v", name, f)
		}
	}
	if f := ScanSource(`const u = "https://api.example.com/x"`, "", func(h string) bool { return h == "api.example.com" }); len(f) != 0 {
		t.Errorf("a declared host must not be reported: %+v", f)
	}
}

// TestScanIgnoresHarmlessText checks that words in comments, strings and
// regular expressions do not trigger findings.
func TestScanIgnoresHarmlessText(t *testing.T) {
	code := "// never call eval(x) or import(y)\n" +
		"/* new Function('x') */\n" +
		"const msg = 'do not use eval( or Function( here';\n" +
		"const t = `template with eval( inside ${1 + 1} text`;\n" +
		"const r = /eval\\(/g; const q = a / b / c;\n" +
		"const o = { fetchCount: 1, selfish: 2, imported: 3 };\n"
	if f := ScanSource(code, "", nil); len(f) != 0 {
		t.Fatalf("unexpected findings: %+v", f)
	}
}

// TestScanModuleOnlyWarns checks browser-module findings never block.
func TestScanModuleOnlyWarns(t *testing.T) {
	f := ScanSource(`eval("1"); new Function("x"); document.cookie`, "module.js", nil)
	if len(f) == 0 {
		t.Fatal("expected warnings")
	}
	for _, x := range f {
		if x.Severity == Block || !strings.HasPrefix(x.Text, "module.js: ") {
			t.Fatalf("unexpected finding: %+v", x)
		}
	}
}

// TestScanModuleLabelsFileName checks that a module's findings carry the
// module file's own name, not a generic one.
func TestScanModuleLabelsFileName(t *testing.T) {
	f := ScanSource(`eval("1")`, "module-kokoro.js", nil)
	if len(f) == 0 || !strings.HasPrefix(f[0].Text, "module-kokoro.js: ") {
		t.Fatalf("findings do not carry the file name: %+v", f)
	}
}

// TestScanCharCodeList checks that fromCharCode flags a list of literal
// character codes (the obfuscation shape) but not ordinary single-argument
// text decoding.
func TestScanCharCodeList(t *testing.T) {
	if f := ScanSource("String.fromCharCode(101, 118, 97, 108)", "", nil); len(f) == 0 {
		t.Error("char-code list not flagged")
	}
	for _, code := range []string{"String.fromCharCode(b)", "String.fromCharCode((acc >> bits) & 0xff)"} {
		if f := ScanSource(code, "", nil); len(f) != 0 {
			t.Errorf("%s flagged: %+v", code, f)
		}
	}
}

// TestScanDeclarationGuard checks that declaring an operation named fetch is
// not mistaken for calling a network API, while an actual call still is.
func TestScanDeclarationGuard(t *testing.T) {
	if f := ScanSource("async function fetch(req) { return req.url; }", "", nil); len(f) != 0 {
		t.Errorf("declaration flagged: %+v", f)
	}
	if f := ScanSource("fetch(url)", "", nil); len(f) == 0 {
		t.Error("call not flagged")
	}
}

// TestScanSkipsUnresolvableHosts checks that hosts under the reserved
// .invalid domain are not reported: they can never resolve, so mentioning
// them (voice modules use frame.invalid as a placeholder base address) is not
// a connection risk. Other undeclared hosts are still reported.
func TestScanSkipsUnresolvableHosts(t *testing.T) {
	for _, name := range []string{"", "module.js"} {
		if f := ScanSource(`const u = "http://frame.invalid/"; const v = "https://x.invalid/y"`, name, nil); len(f) != 0 {
			t.Errorf("name %q: unresolvable hosts reported: %+v", name, f)
		}
	}
	if f := ScanSource(`const u = "https://evil.example.org/x"`, "module.js", nil); len(f) == 0 {
		t.Error("an undeclared resolvable host must still be reported")
	}
}

// TestStaging checks single use, expiry and the limit on waiting uploads.
func TestStaging(t *testing.T) {
	s := NewStaging(time.Minute, 2)
	now := time.Now()
	s.now = func() time.Time { return now }
	p, r := &Package{}, &Review{}
	a, _, err := s.Put(p, r)
	if err != nil || len(a) != 32 {
		t.Fatal(a, err)
	}
	b, _, _ := s.Put(p, r)
	if _, _, err := s.Put(p, r); !errors.Is(err, ErrTooMany) {
		t.Fatalf("third upload: %v", err)
	}
	if _, ok := s.Take(a); !ok {
		t.Fatal("take")
	}
	if _, ok := s.Take(a); ok {
		t.Fatal("a token must work once")
	}
	s.Drop(b)
	if _, ok := s.Take(b); ok {
		t.Fatal("dropped package still there")
	}
	c, _, _ := s.Put(p, r)
	now = now.Add(2 * time.Minute)
	if _, ok := s.Take(c); ok {
		t.Fatal("expired package still there")
	}
}

// TestInspectRecords checks the review text for records: which fields the agent
// can search, which stay private, and what an update changes.
func TestInspectRecords(t *testing.T) {
	head := strings.Replace(header, "adapter: inference", "adapter: channel\nidentifiers: [email]", 1) +
		"records:\n  notes:\n    fields:\n      body: { class: content, type: string }\n      owner: { type: string }\n"
	p := open(t, head, "")
	r := inspect(t, p, nil)
	var row *Row
	for i := range r.Permissions {
		if r.Permissions[i].Kind == "records" {
			row = &r.Permissions[i]
		}
	}
	if row == nil || row.Risk != "medium" || !strings.Contains(row.Detail, "can search these fields: body") ||
		!strings.Contains(row.Detail, "private") || !strings.Contains(row.Detail, "owner") {
		t.Fatalf("records row: %+v", r.Permissions)
	}

	// An update that exposes a previously private field warns; one that hides a field says so.
	old := pluginmetaRecords("notes", map[string]string{"body": "data", "owner": "content"})
	up := inspect(t, p, func(e *Env) {
		e.Lookup = func(context.Context, string) (Existing, error) {
			return Existing{Found: true, Version: "0.9.0", Records: old}, nil
		}
	})
	if !has(up, Warn, "notes.body") || !has(up, Info, "notes.owner") {
		t.Fatalf("upgrade findings: %+v", up.Findings)
	}
}

// pluginmetaRecords builds a one-collection declaration of string fields.
func pluginmetaRecords(collection string, classes map[string]string) pluginmeta.Records {
	f := map[string]pluginmeta.RecordField{}
	for name, class := range classes {
		f[name] = pluginmeta.RecordField{Class: class, Type: pluginmeta.TypeString}
	}
	return pluginmeta.Records{collection: {Fields: f}}
}

// TestCardFiles checks card templates are read only when declared and that a
// failing template blocks the review.
func TestCardFiles(t *testing.T) {
	head := strings.Replace(header, "adapter: inference", "adapter: mcp", 1) + "cards:\n  - name: one\n    file: one.html\n"
	code := "export async function run() { return 1 }"
	p, err := Open(makeZip(t, "plugin.js", source(head, code), "one.html", "<b>{{.x}}</b>"))
	if err != nil || len(p.Cards["one.html"]) == 0 {
		t.Fatalf("open: %v", err)
	}
	if r := inspect(t, p, nil); r.Blocked {
		t.Fatalf("good card blocked: %+v", r.Findings)
	}
	if _, err := Open(makeZip(t, "plugin.js", source(header, code), "one.html", "<b>x</b>")); err == nil {
		t.Fatal("undeclared card file accepted")
	}
	bad, err := Open(makeZip(t, "plugin.js", source(head, code), "one.html", "<script>x</script>"))
	if err != nil {
		t.Fatal(err)
	}
	if r := inspect(t, bad, nil); !r.Blocked {
		t.Fatal("scripted card not blocked")
	}
	missing := open(t, head, code)
	if r := inspect(t, missing, nil); !r.Blocked {
		t.Fatal("missing card file not blocked")
	}
}

// voiceEnginesHeader builds a multi-engine voice header pinning the given
// per-engine modules, with the engine setting declared as their enum.
func voiceEnginesHeader(modA, modB string) string {
	pin := func(m string) string {
		sum := sha256.Sum256([]byte(m))
		return fmt.Sprintf("{ sha256: %x, size: %d }", sum, len(m))
	}
	fileSum := sha256.Sum256([]byte("0123456789"))
	engine := func(id, label, detail, voices, mod, mem, base string) string {
		return fmt.Sprintf(`    - id: %s
      label: %s
      detail: %s
      version: 1.0.0
      voices:
%s      module: %s
      requirements: { webgpu: none, wasm_threads: false, min_memory_mb: %s }
      sources:
        - id: hub
          base_url: %s
          licence: MIT
          version: "1"
          files:
            - { path: model.bin, sha256: %x, size: 10 }
`, id, label, detail, voices, pin(mod), mem, base, fileSum)
	}
	return `id: voice
name: Voice
version: 1.0.0
adapter: voice
purpose: Speak.
author: Maker
published: "2026-01-31"
permissions:
  helpers: [log]
settings:
  - name: engine
    label: Engine
    type: enum
    options: [alpha, beta]
voice:
  kind: tts
  runtime: browser
  engine_setting: engine
  engines:
` + engine("alpha", "Alpha", "Best sound", "        - { id: one, label: One, gender: female, language: en-US }\n", modA, "512", "https://models.example.com/a/") +
		engine("beta", "Beta", "Quick start", "        - { id: two, label: Two, gender: male, language: en-US }\n", modB, "256", "https://models.example.com/b/")
}

// TestInspectVoiceEngineModules checks the per-engine module files of a
// multi-engine voice package: collected by Open, pinned and load-checked by
// Inspect, and refused in every wrong shape.
func TestInspectVoiceEngineModules(t *testing.T) {
	modA, modB := "export const a = 1;", "export const b = 2;"
	head := voiceEnginesHeader(modA, modB)
	zipWith := func(head string, files ...string) *Package {
		all := append([]string{"plugin.js", source(head, "")}, files...)
		p, err := Open(makeZip(t, all...))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Both engine modules present and matching: Open collects them by engine
	// id and the review passes.
	p := zipWith(head, "module-alpha.js", modA, "module-beta.js", modB)
	if len(p.Modules) != 2 || string(p.Modules["alpha"]) != modA || string(p.Modules["beta"]) != modB {
		t.Fatalf("engine modules not collected: %+v", p.Modules)
	}
	if r := inspect(t, p, nil); r.Blocked {
		t.Fatalf("matching engine modules must pass: %+v", r.Findings)
	}
	// A missing engine module blocks.
	if r := inspect(t, zipWith(head, "module-alpha.js", modA), nil); !has(r, Block, "needs its module-beta.js") {
		t.Fatalf("missing engine module: %+v", r.Findings)
	}
	// A pin mismatch blocks.
	if r := inspect(t, zipWith(head, "module-alpha.js", modA, "module-beta.js", "export const b = 3;"), nil); !has(r, Block, "does not match") {
		t.Fatalf("engine pin mismatch: %+v", r.Findings)
	}
	// A module file for an engine the metadata does not list blocks.
	if r := inspect(t, zipWith(head, "module-alpha.js", modA, "module-beta.js", modB, "module-gamma.js", modA), nil); !has(r, Block, "does not list") {
		t.Fatalf("unknown engine module: %+v", r.Findings)
	}
	// A flat module.js on a multi-engine plugin blocks.
	if r := inspect(t, zipWith(head, "module.js", modA, "module-alpha.js", modA, "module-beta.js", modB), nil); !has(r, Block, "not a module.js") {
		t.Fatalf("flat module on multi-engine plugin: %+v", r.Findings)
	}
	// Per-engine modules on a flat plugin block.
	flat := zipWith(voiceHeader(modA), "module-alpha.js", modA)
	if r := inspect(t, flat, nil); !has(r, Block, "not per-engine modules") {
		t.Fatalf("engine modules on flat plugin: %+v", r.Findings)
	}
	// A file name that is not a valid engine module name is refused by Open.
	if _, err := Open(makeZip(t, "plugin.js", source(head, ""), "module-Alpha.js", modA)); err == nil {
		t.Error("invalid engine module file name accepted")
	}
}

// TestScanClosesEvasionTricks checks the scanner evasions found in review:
// division after a close brace blanking the rest of the line, indirect eval,
// dot-preceded Function calls and value-form .constructor references. Clean
// code around the same shapes must stay quiet.
func TestScanClosesEvasionTricks(t *testing.T) {
	blocks := map[string]string{
		"division hides eval":   `let o = {} / 2; eval(payload)`,
		"division hides import": "let o = {} / 2; await import('https://x.example/a.js')",
		"indirect eval":         `(0,eval)(payload)`,
		"parenthesized eval":    `(eval)(payload)`,
		"eval passed around":    `const f = eval; f(payload)`,
		"global Function":       `globalThis.Function("return 1")()`,
		"constructor value":     `const c = x.constructor; c("return 1")`,
	}
	for name, code := range blocks {
		f := ScanSource(code, "", nil)
		if len(f) == 0 || f[0].Severity != Block {
			t.Errorf("%s: want a block, got %+v", name, f)
		}
	}
	clean := map[string]string{
		"plain division":    `let o = {} / 2;`,
		"regex after brace": `if (x) {} /re/.test(y);`,
		"own Function call": `const r = calc.Function(2);`,
		"regex with parens": `const r = /a(b)c/; const n = r.test(x) ? 1 / 2 : 0;`,
		"division chain":    `const q = a / b / c;`,
		"object then regex": "const re = /x+/; const o = { a: 1 };",
	}
	for name, code := range clean {
		if f := ScanSource(code, "", nil); len(f) != 0 {
			t.Errorf("%s: unexpected findings %+v", name, f)
		}
	}
}

// TestUnsafeHostBypasses checks that the fixed-destination host screen cannot
// be dodged with a trailing DNS root dot or a shorthand IP form, while
// ordinary public names still pass.
func TestUnsafeHostBypasses(t *testing.T) {
	for _, raw := range []string{
		"https://metadata.google.internal./",
		"https://printer.local./",
		"https://127.1/",
		"https://0x7f.1/",
		"https://0177.0.0.1/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if reason := unsafeHost(u); reason == "" {
			t.Errorf("%s passed the host screen", raw)
		}
	}
	for _, raw := range []string{
		"https://api.example.com/",
		"https://api.example.com./",
		"https://service123.example.com/",
		// A numeric first label is still a name when the rest is not numeric.
		"https://2130706433.example.com/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if reason := unsafeHost(u); reason != "" {
			t.Errorf("%s blocked: %s", raw, reason)
		}
	}
}

// TestInspectSettingDefaultHosts checks that a url setting default or preset
// value pointing at a host the fixed-destination screen refuses draws a
// warning (not a block), while a public https default stays quiet.
func TestInspectSettingDefaultHosts(t *testing.T) {
	extra := `
  - name: endpoint
    label: Endpoint
    type: url
    default: http://127.0.0.1:11434/
presets:
  - id: local
    label: Local server
    name: local
    settings:
      endpoint: http://localhost:8080/
`
	head := header + extra
	p := open(t, head, "export default {};")
	r := inspect(t, p, nil)
	if r.Blocked {
		t.Fatalf("default host warning blocked the plugin: %+v", r.Findings)
	}
	if !has(r, Warn, "127.0.0.1:11434") {
		t.Fatalf("no warning for the unsafe default: %+v", r.Findings)
	}
	if !has(r, Warn, "localhost:8080") {
		t.Fatalf("no warning for the unsafe preset: %+v", r.Findings)
	}

	good := open(t, header+`
  - name: endpoint
    label: Endpoint
    type: url
    default: https://api.example.com/
`, "export default {};")
	if r := inspect(t, good, nil); has(r, Warn, "default") {
		t.Fatalf("public https default warned: %+v", r.Findings)
	}
}
