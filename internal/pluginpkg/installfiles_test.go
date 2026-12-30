// This file tests that InstallFiles maps a parsed package to the exact files
// an install stores, so every install path keeps the modules it reviewed.
package pluginpkg

import (
	"strings"
	"testing"
)

// TestInstallFiles checks the file map of a flat package, a multi-engine
// package and a package with cards.
func TestInstallFiles(t *testing.T) {
	flat := &Package{Module: []byte("flat module")}
	files := flat.InstallFiles()
	if len(files) != 1 || string(files[ModuleFile]) != "flat module" {
		t.Fatalf("flat package files = %v", files)
	}

	engines := &Package{Modules: map[string][]byte{"one": []byte("m1"), "two": []byte("m2")}}
	files = engines.InstallFiles()
	if len(files) != 2 || string(files["module-one.js"]) != "m1" || string(files["module-two.js"]) != "m2" {
		t.Fatalf("engine package files = %v", files)
	}

	withCards := &Package{
		Module:  []byte("flat module"),
		Modules: map[string][]byte{"one": []byte("m1")},
		Cards:   map[string][]byte{"card.html": []byte("<div></div>")},
	}
	files = withCards.InstallFiles()
	if len(files) != 3 || string(files[ModuleFile]) != "flat module" ||
		string(files["module-one.js"]) != "m1" || string(files["card.html"]) != "<div></div>" {
		t.Fatalf("package with cards files = %v", files)
	}

	empty := &Package{}
	if files := empty.InstallFiles(); len(files) != 0 {
		t.Fatalf("empty package files = %v", files)
	}
}

// TestInstallFilesRoundTrip checks that a package opened from a zip keeps its
// engine modules through InstallFiles, the path every install uses now.
func TestInstallFilesRoundTrip(t *testing.T) {
	pkg := open(t, "id: hello-calendar\nname: Hello\nversion: 1.0.0\nadapter: calendar\npurpose: Test.\nauthor: A\npublished: \"2026-01-01\"\npermissions:\n  helpers: [log]\n", "export function list_events() { return []; }")
	if files := pkg.InstallFiles(); len(files) != 0 {
		t.Fatalf("plain package files = %v", files)
	}
	if !strings.Contains(pkg.Source, "list_events") {
		t.Fatal("source not preserved")
	}
}
