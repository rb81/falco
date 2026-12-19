// Tests for the project index generator: it must describe packages, front-end
// files and docs from a small fixture tree, give the same output every time, and
// report a stale index in -check mode.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree creates the given files (path -> content) under a temporary root.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fixture is a tiny repository with one example of each thing the index covers.
var fixture = map[string]string{
	"cmd/tool/main.go":              "// Command tool does one thing.\npackage main\n",
	"internal/a/a.go":               "// Package a stores things. More words. See docs/missing.md and docs/b.md.\npackage a\n",
	"internal/b/b.go":               "// This file is the b helper | with a pipe.\npackage b\n",
	"internal/b/b_test.go":          "// Tests for b.\npackage b\n",
	"internal/c/c_test.go":          "// Only tests live here.\npackage c\n",
	"internal/web/static/x.js":      "// x.js\n",
	"internal/web/static/x.test.js": "// not listed\n",
	"internal/web/testdata/skip.go": "package skip\n",
	"docs/a.md":                     "<!-- How a works. More words. -->\n# A docs\n\nIgnored paragraph.\n",
	"docs/b.md":                     "# B docs\n\n> A quote that is skipped.\n\nB explains the\nb helper. Second sentence.\n",
	"docs/c.md":                     "# C docs\n\n*An italic note.*\n\n```sh\ngo run .\n\nmore\n```\n\n- a list item\n\n`code` starts this **paragraph**. It ends.\n",
	"docs/INDEX.md":                 "old",
}

// TestBuildDescribesTheTree checks every kind of row the index produces.
func TestBuildDescribesTheTree(t *testing.T) {
	out, err := build(writeTree(t, fixture))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| `cmd/tool` | Command tool does one thing. |  |",
		"| `internal/a` | Package a stores things. | [a](a.md), [b](b.md) |",
		"| `internal/b` | This file is the b helper \\| with a pipe. | [b](b.md) |",
		"| `internal/c` | Only tests live here. | [c](c.md) |",
		"- `internal/web/static/`: x.js\n",
		"| [A docs](a.md) | How a works. |",
		"| [B docs](b.md) | B explains the b helper. |",
		"| [C docs](c.md) | `code` starts this paragraph. |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("index is missing %q\n%s", want, out)
		}
	}
	for _, bad := range []string{"skip", "x.test.js", "INDEX.md", "old"} {
		if strings.Contains(out, bad) {
			t.Errorf("index should not mention %q", bad)
		}
	}
}

// TestBuildIsStable checks that two runs give identical output, so the index
// only changes when the repository does.
func TestBuildIsStable(t *testing.T) {
	root := writeTree(t, fixture)
	first, _ := build(root)
	second, _ := build(root)
	if first != second {
		t.Fatal("two runs gave different output")
	}
}

// TestCheckMode checks that -check fails on a stale or missing index and passes
// once the index has been written.
func TestCheckMode(t *testing.T) {
	root := writeTree(t, fixture)
	if err := run(root, true); err == nil {
		t.Fatal("check passed on a stale index")
	}
	if err := run(root, false); err != nil {
		t.Fatal(err)
	}
	if err := run(root, true); err != nil {
		t.Fatalf("check failed on a fresh index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal/d.go"), []byte("// New.\npackage d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(root, true); err == nil {
		t.Fatal("check passed after a package was added")
	}
}

// TestWrongRootFails checks that a folder with no docs/ is rejected instead of
// producing an empty index.
func TestWrongRootFails(t *testing.T) {
	if _, err := build(t.TempDir()); err == nil {
		t.Fatal("expected an error for a root without docs")
	}
}
