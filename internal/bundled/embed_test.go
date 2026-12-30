// This file checks that every synced source file in the package directory is
// actually embedded, so a file the sync adds cannot sit in the repository
// unwired while the binary silently ships without it.
package bundled

import (
	"os"
	"strings"
	"testing"
)

// TestSyncedFilesAreEmbedded checks that every non-Go file in internal/bundled
// — the synced plugin sources and card templates, minus the sources.txt
// manifest — is named in a //go:embed directive in bundled.go.
func TestSyncedFilesAreEmbedded(t *testing.T) {
	data, err := os.ReadFile("bundled.go")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasSuffix(name, ".go") || name == "sources.txt" {
			continue
		}
		if !strings.Contains(string(data), "go:embed "+name+"\n") {
			t.Errorf("%s is not embedded in bundled.go; wire it up or remove it", name)
		}
	}
}
