// This test keeps plugin updates from slipping through the cracks: every page
// that lists plugin instances must build its rows with viewOf, which adds the
// waiting update. Calling viewInstance directly would hide updates on that page.
package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstanceViewsShowUpdates fails when a web file builds an instance view
// without the update information.
func TestInstanceViewsShowUpdates(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// viewOf itself, in models.go, is an allowed caller. So are the provider
		// create and update replies in providers.go, which describe the one
		// instance just saved.
		if f != "models.go" && f != "providers.go" && strings.Contains(string(src), "viewInstance(") {
			t.Errorf("%s calls viewInstance; use s.viewOf so updates are shown", f)
		}
	}
}
