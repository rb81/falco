// This test enforces the plugin architecture rule: the core, the adapters and
// the web interface never name a plugin or a vendor. A plugin reaches the core
// only through its adapter, and adapters find plugins by the adapter field in
// their metadata. Only the bundled plugins themselves, the test files and the
// vendored JavaScript engine may use these names.
package arch

import (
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
var vendors = []string{"openrouter", "openai", "anthropic", "ollama", "exa", "zoho", "fastmail", "gmail", "google", "outlook", "icloud", "telegram"}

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
	for _, src := range []string{bundled.OpenAICompatible, bundled.MCP, bundled.CalDAV, bundled.SMTP, bundled.IMAP} {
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
