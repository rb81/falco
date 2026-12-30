// Tests for the registry builder: it publishes a fixture plugin into the
// expected layout, produces the same bytes every time, enforces immutable
// published versions, refuses blocked or malformed plugins, and reports stale
// generated files in -check mode.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/pluginpkg"
	"falco/internal/pluginstore"
)

// writeTree creates the given files (slash path -> content) under a temporary
// root and returns the root.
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

// helloPlugin is a minimal valid plugin source at the given version, with the
// given purpose text so tests can change content without breaking the review.
func helloPlugin(version, purpose string) string {
	return `/*
---
id: hello-calendar
name: Hello Calendar
version: ` + version + `
author: Test Author
published: "2026-01-01"
adapter: calendar
purpose: ` + purpose + `
permissions:
  helpers: [log]
---
*/
export function list_events() { return []; }
`
}

// helloTree returns a registry fixture with one plugin source at version.
func helloTree(version, purpose string) map[string]string {
	return map[string]string{
		"plugins/hello-calendar/src/plugin.js": helloPlugin(version, purpose),
	}
}

// readIndex parses the generated index.yaml of root.
func readIndex(t *testing.T, root string) *pluginstore.Index {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "index.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := pluginstore.ParseIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

// TestBuildPublishesPlugin covers the happy path: the version directory, the
// root mirrors and the index are written, and the zip opens as a package.
func TestBuildPublishesPlugin(t *testing.T) {
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	if err := run(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"index.yaml",
		"plugins/hello-calendar/plugin.zip",
		"plugins/hello-calendar/plugin.yaml",
		"plugins/hello-calendar/versions/1.0.0/plugin.zip",
		"plugins/hello-calendar/versions/1.0.0/plugin.yaml",
		"plugins/hello-calendar/versions/1.0.0/src/plugin.js",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Errorf("expected generated file %s: %v", name, err)
		}
	}
	idx := readIndex(t, root)
	if len(idx.Plugins) != 1 {
		t.Fatalf("expected 1 plugin in the index, got %d", len(idx.Plugins))
	}
	p := idx.Plugins[0]
	if p.ID != "hello-calendar" || p.Latest != "1.0.0" || len(p.Versions) != 1 {
		t.Fatalf("unexpected index entry: %+v", p)
	}
	v := p.Versions[0]
	sum := sha256.Sum256([]byte(helloPlugin("1.0.0", "A test plugin.")))
	if v.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("digest = %s, want the SHA-256 of plugin.js", v.Digest)
	}
	if v.URL != "plugins/hello-calendar/versions/1.0.0/plugin.zip" {
		t.Errorf("url = %q", v.URL)
	}
	zipData, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	zipSum := sha256.Sum256(zipData)
	if v.ZipSHA256 != hex.EncodeToString(zipSum[:]) || v.Size != len(zipData) {
		t.Errorf("index zip hash or size does not match the published zip")
	}
	if _, err := pluginpkg.Open(zipData); err != nil {
		t.Errorf("published zip does not open as a plugin package: %v", err)
	}
	mirror, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if string(mirror) != string(zipData) {
		t.Errorf("root mirror differs from the latest version zip")
	}
}

// TestBuildDeterministic checks that the same source produces the same bytes.
func TestBuildDeterministic(t *testing.T) {
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	first, err := build(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := build(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	key := "plugins/hello-calendar/versions/1.0.0/plugin.zip"
	if string(first.files[key]) != string(second.files[key]) {
		t.Errorf("two builds of the same source produced different zips")
	}
	if string(first.files["index.yaml"]) != string(second.files["index.yaml"]) {
		t.Errorf("two builds produced different index.yaml")
	}
}

// TestCheckMode covers -check: it passes right after a build and fails when
// the source changed without a version bump.
func TestCheckMode(t *testing.T) {
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	ctx := context.Background()
	if err := run(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, root, true); err != nil {
		t.Fatalf("check after build: %v", err)
	}
	// Change the source without bumping the version.
	if err := os.WriteFile(filepath.Join(root, "plugins/hello-calendar/src/plugin.js"),
		[]byte(helloPlugin("1.0.0", "Changed purpose.")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, root, true); err == nil {
		t.Fatalf("check passed although the source changed under a published version")
	}
	if err := run(ctx, root, false); err == nil || !strings.Contains(err.Error(), "bump the version") {
		t.Fatalf("build error = %v, want a bump-the-version error", err)
	}
}

// TestVersionBump covers publishing a second version: the old version stays
// untouched, the index lists both, and the root mirror moves to the new one.
func TestVersionBump(t *testing.T) {
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	ctx := context.Background()
	if err := run(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	oldZip, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plugins/hello-calendar/src/plugin.js"),
		[]byte(helloPlugin("1.1.0", "A test plugin, now better.")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, root, true); err != nil {
		t.Fatalf("check after version bump: %v", err)
	}
	idx := readIndex(t, root)
	p := idx.Plugins[0]
	if p.Latest != "1.1.0" || len(p.Versions) != 2 {
		t.Fatalf("unexpected index entry after bump: %+v", p)
	}
	newOldZip, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if string(oldZip) != string(newOldZip) {
		t.Errorf("the published 1.0.0 zip changed when 1.1.0 was published")
	}
	mirror, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	newZip, err := os.ReadFile(filepath.Join(root, "plugins/hello-calendar/versions/1.1.0/plugin.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if string(mirror) != string(newZip) {
		t.Errorf("root mirror did not move to the new version")
	}
}

// TestBlockedPlugin checks that a review-blocking plugin fails the build.
func TestBlockedPlugin(t *testing.T) {
	src := strings.Replace(helloPlugin("1.0.0", "A test plugin."), "author: Test Author\n", "", 1)
	root := writeTree(t, map[string]string{"plugins/hello-calendar/src/plugin.js": src})
	err := run(context.Background(), root, false)
	if err == nil || !strings.Contains(err.Error(), "author") {
		t.Fatalf("build error = %v, want a missing-author block", err)
	}
}

// TestIDMismatch checks that the directory name must equal the frontmatter id.
func TestIDMismatch(t *testing.T) {
	root := writeTree(t, map[string]string{
		"plugins/other-name/src/plugin.js": helloPlugin("1.0.0", "A test plugin."),
	})
	err := run(context.Background(), root, false)
	if err == nil || !strings.Contains(err.Error(), "does not match the directory name") {
		t.Fatalf("build error = %v, want an id mismatch error", err)
	}
}

// TestExtraSourceFile checks that src/ refuses files that are not part of a
// plugin package.
func TestExtraSourceFile(t *testing.T) {
	files := helloTree("1.0.0", "A test plugin.")
	files["plugins/hello-calendar/src/notes.txt"] = "not a package file"
	root := writeTree(t, files)
	err := run(context.Background(), root, false)
	if err == nil || !strings.Contains(err.Error(), "may only contain") {
		t.Fatalf("build error = %v, want a source-file error", err)
	}
}

// TestOlderVersion checks that a candidate older than the latest published
// version is refused.
func TestOlderVersion(t *testing.T) {
	root := writeTree(t, helloTree("1.1.0", "A test plugin."))
	ctx := context.Background()
	if err := run(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plugins/hello-calendar/src/plugin.js"),
		[]byte(helloPlugin("1.0.5", "A test plugin.")), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(ctx, root, false)
	if err == nil || !strings.Contains(err.Error(), "not newer than the latest published") {
		t.Fatalf("build error = %v, want a not-newer error", err)
	}
}

// TestCorruptPublished checks that a published zip that no longer matches its
// recorded hash fails the build.
func TestCorruptPublished(t *testing.T) {
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	ctx := context.Background()
	if err := run(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/plugin.zip")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	data[0] ^= 0xff
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	err = run(ctx, root, true)
	if err == nil || !strings.Contains(err.Error(), "does not match the hash") {
		t.Fatalf("check error = %v, want a hash mismatch error", err)
	}
}

// TestSameCode checks that immutability compares source content, not zip
// bytes: identical content with different zip bytes is the same code, and any
// content change is different code.
func TestSameCode(t *testing.T) {
	base := pluginstore.VersionFile{
		Digest: "abc",
		Files:  []pluginstore.FileInfo{{Name: "plugin.js", Size: 10, SHA256: "def"}},
	}
	a := &versionEntry{meta: base, zip: []byte("zip-a")}
	b := &versionEntry{meta: base, zip: []byte("zip-b-different-bytes")}
	if !sameCode(a, b) {
		t.Errorf("same content with different zip bytes must be the same code")
	}
	c := &versionEntry{meta: pluginstore.VersionFile{Digest: "abc", Files: []pluginstore.FileInfo{{Name: "plugin.js", Size: 10, SHA256: "changed"}}}}
	if sameCode(a, c) {
		t.Errorf("different file hash must be different code")
	}
	d := &versionEntry{meta: pluginstore.VersionFile{Digest: "changed", Files: base.Files}}
	if sameCode(a, d) {
		t.Errorf("different plugin.js digest must be different code")
	}
}

// TestEmptyRegistry checks that a registry without plugins still gets an
// index, so a fresh repository is valid.
func TestEmptyRegistry(t *testing.T) {
	root := t.TempDir()
	if err := run(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, root)
	if len(idx.Plugins) != 0 {
		t.Fatalf("expected no plugins, got %d", len(idx.Plugins))
	}
	if err := run(context.Background(), root, true); err != nil {
		t.Fatalf("check on empty registry: %v", err)
	}
}
