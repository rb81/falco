// This file checks that the plugin scanner does not block the plugins that
// ship with Falco, so its rules are not stricter than real plugin code.
package bundled

import (
	"testing"

	"falco/internal/pluginpkg"
)

// TestScannerAcceptsOfficialPlugins scans every bundled plugin and module.
func TestScannerAcceptsOfficialPlugins(t *testing.T) {
	for i, e := range entries() {
		id := newCatalogMeta(t, i)
		for _, f := range pluginpkg.ScanSource(e.Source, "", nil) {
			if f.Severity == pluginpkg.Block {
				t.Errorf("%s: %s", id, f.Text)
			} else {
				t.Logf("%s: %s: %s", id, f.Severity, f.Text)
			}
		}
		if len(e.Module) > 0 {
			for _, f := range pluginpkg.ScanSource(string(e.Module), pluginpkg.ModuleFile, nil) {
				if f.Severity == pluginpkg.Block {
					t.Errorf("%s module: %s", id, f.Text)
				}
				t.Logf("%s module: %s: %s", id, f.Severity, f.Text)
			}
		}
		for engineID, b := range e.EngineModules {
			for _, f := range pluginpkg.ScanSource(string(b), pluginpkg.EngineModuleFile(engineID), nil) {
				if f.Severity == pluginpkg.Block {
					t.Errorf("%s module %s: %s", id, engineID, f.Text)
				}
				t.Logf("%s module %s: %s: %s", id, engineID, f.Severity, f.Text)
			}
		}
	}
}

// newCatalogMeta returns the id of bundled entry i.
func newCatalogMeta(t *testing.T, i int) string {
	t.Helper()
	cat, _ := newCatalog(t)
	return cat.metas[i].ID
}

// TestOfficialPluginsNameTheirMaker checks every shipped plugin gives the
// provenance a user would see in a review.
func TestOfficialPluginsNameTheirMaker(t *testing.T) {
	cat, _ := newCatalog(t)
	for _, m := range cat.metas {
		if m.Author == "" || m.Published == "" || m.Licence == "" {
			t.Errorf("%s: missing author, published or licence", m.ID)
		}
	}
}
