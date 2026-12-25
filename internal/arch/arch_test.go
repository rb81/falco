// Package arch holds the test that enforces the plugin architecture rule (see
// docs/architecture-rules.md): the core, the adapters and
// the web interface never name a plugin or a vendor. A plugin reaches the core
// only through its adapter, and adapters find plugins by the adapter field in
// their metadata. Only the bundled plugins themselves, the test files and the
// vendored JavaScript engine may use these names.
package arch

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"falco/internal/bundled"
	"falco/internal/pluginmeta"
)

// vendors are service and product names that belong inside plugins only.
var vendors = []string{"openrouter", "openai", "anthropic", "ollama", "exa", "zoho", "fastmail", "gmail", "google", "outlook", "icloud", "telegram", "whisper", "kokoro", "moonshine", "paradee", "mesm", "elevenlabs"}

// allowedFiles are the only non-plugin places where a vendor word may appear
// because it names a wire protocol, not a plugin.
var allowedFiles = map[string]string{
	"internal/chatcompletions/codec.go": "openai", // the protocol is called the OpenAI Chat Completions protocol
}

// pluginWords returns the ids of the bundled plugins, minus the ones that are
// also the name of an adapter (the adapter name is part of the core).
func pluginWords(t *testing.T) []string {
	t.Helper()
	var words []string
	for _, src := range []string{bundled.OpenAICompatible, bundled.MCP, bundled.CalDAV, bundled.SMTP, bundled.IMAP, bundled.STTWhisper, bundled.TTSKokoro, bundled.STTMoonshine, bundled.TTSHeart, bundled.WebScraper} {
		m, err := pluginmeta.Parse(strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		if !pluginmeta.IsAdapter(m.ID) {
			words = append(words, m.ID)
		}
	}
	return words
}

// TestCoreNamesNoPlugin scans every production source file outside the plugins.
func TestCoreNamesNoPlugin(t *testing.T) {
	var parts []string
	for _, w := range append(append([]string{}, vendors...), pluginWords(t)...) {
		parts = append(parts, regexp.QuoteMeta(w))
	}
	banned := regexp.MustCompile(`(?i)\b(` + strings.Join(parts, "|") + `)\b`)
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "internal/bundled" || rel == "internal/pluginrt/qjs" || rel == "internal/arch" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".js", ".html", ".css":
		default:
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range banned.FindAllString(line, -1) {
				if strings.EqualFold(allowedFiles[rel], m) {
					continue
				}
				t.Errorf("%s:%d names %q; plugin and vendor names belong inside plugins only", rel, i+1, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// workerSide are the packages that build, store or run workers and their tools.
// Hard requirement: workers never receive personality, general instructions,
// workspace instructions or any other user-configured agent instruction text;
// the only instruction-like text a worker sees is the brief the chat agent
// writes. So none of these may reach the packages that hold that text, even
// through other packages. (The inference and chatcompletions packages also
// serve the chat agent, so they are covered by tests that read the real
// request bodies instead; see internal/inference/worker_isolation_test.go.)
var workerSide = []string{"internal/workers", "internal/runner", "internal/workertools"}

// userInstructionPackages hold the user-configured instruction text.
var userInstructionPackages = []string{"internal/instructions", "internal/workspaces", "internal/voice"}

// moduleImports returns the in-module packages each package imports, read
// from the non-test source files.
func moduleImports(t *testing.T, root string) map[string][]string {
	t.Helper()
	graph := map[string][]string{}
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		pkg := filepath.ToSlash(rel)
		for _, imp := range file.Imports {
			if name := strings.Trim(imp.Path.Value, `"`); strings.HasPrefix(name, "falco/") {
				graph[pkg] = append(graph[pkg], strings.TrimPrefix(name, "falco/"))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

// TestWorkersNeverImportUserInstructions fails if a worker-side package can
// reach the instructions or workspaces packages, directly or indirectly.
func TestWorkersNeverImportUserInstructions(t *testing.T) {
	graph := moduleImports(t, filepath.Join("..", ".."))
	banned := map[string]bool{}
	for _, p := range userInstructionPackages {
		banned[p] = true
	}
	for _, start := range workerSide {
		if _, ok := graph[start]; !ok {
			t.Fatalf("%s has no sources; update workerSide", start)
		}
		seen := map[string]bool{start: true}
		queue := []string{start}
		for len(queue) > 0 {
			pkg := queue[0]
			queue = queue[1:]
			for _, dep := range graph[pkg] {
				if banned[dep] {
					t.Errorf("%s imports %s (through %s); workers must never receive user-configured instruction text", start, dep, pkg)
				}
				if !seen[dep] {
					seen[dep] = true
					queue = append(queue, dep)
				}
			}
		}
	}
}
