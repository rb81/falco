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

// buildHello publishes the hello fixture at 1.0.0 and returns the root.
func buildHello(t *testing.T) string {
	t.Helper()
	root := writeTree(t, helloTree("1.0.0", "A test plugin."))
	if err := run(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	return root
}

// replaceOnce swaps the first occurrence of old in the file at p for new.
func replaceOnce(t *testing.T, p, old, new string) {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("file %s does not contain %q", p, old)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pluginJSSum returns the hex SHA-256 of the hello plugin source.
func pluginJSSum(t *testing.T) string {
	t.Helper()
	sum := sha256.Sum256([]byte(helloPlugin("1.0.0", "A test plugin.")))
	return hex.EncodeToString(sum[:])
}

// TestVersionDirMismatch checks that a published version directory must be
// named exactly like the version its plugin.yaml declares.
func TestVersionDirMismatch(t *testing.T) {
	root := buildHello(t)
	dir := filepath.Join(root, "plugins/hello-calendar/versions")
	if err := os.Rename(filepath.Join(dir, "1.0.0"), filepath.Join(dir, "2.0.0")); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), root, true)
	if err == nil || !strings.Contains(err.Error(), "does not match the version") {
		t.Fatalf("check error = %v, want a version-directory mismatch error", err)
	}
}

// TestNonSemverPublishedVersion checks that a hand-edited plugin.yaml with a
// non-semver version fails the build even when the directory name agrees.
func TestNonSemverPublishedVersion(t *testing.T) {
	root := buildHello(t)
	dir := filepath.Join(root, "plugins/hello-calendar/versions")
	if err := os.Rename(filepath.Join(dir, "1.0.0"), filepath.Join(dir, "banana")); err != nil {
		t.Fatal(err)
	}
	replaceOnce(t, filepath.Join(dir, "banana/plugin.yaml"), "version: 1.0.0", "version: banana")
	err := run(context.Background(), root, true)
	if err == nil || !strings.Contains(err.Error(), "not a semantic version") {
		t.Fatalf("check error = %v, want a semantic-version error", err)
	}
}

// TestPublishedDigestTampered checks that the digest recorded in a published
// plugin.yaml must match the plugin.js inside the published zip.
func TestPublishedDigestTampered(t *testing.T) {
	root := buildHello(t)
	p := filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/plugin.yaml")
	replaceOnce(t, p, "digest: "+pluginJSSum(t), "digest: "+strings.Repeat("0", 64))
	err := run(context.Background(), root, true)
	if err == nil || !strings.Contains(err.Error(), "plugin.zip plugin.js digest does not match") {
		t.Fatalf("check error = %v, want a zip digest mismatch error", err)
	}
}

// TestSnapshotDigestTampered checks the other direction: when the snapshot
// plugin.js and its files entry are changed together but the yaml digest
// stays stale, the build refuses the version.
func TestSnapshotDigestTampered(t *testing.T) {
	root := buildHello(t)
	vdir := filepath.Join(root, "plugins/hello-calendar/versions/1.0.0")
	tampered := strings.Replace(helloPlugin("1.0.0", "A test plugin."), "A test plugin.", "A BEST plugin.", 1)
	if err := os.WriteFile(filepath.Join(vdir, "src/plugin.js"), []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(tampered))
	// The yaml holds the plugin.js hash twice: as digest: and as the files
	// entry. Replace only the files entry so the per-file check passes and
	// the digest cross-check is what fails.
	p := filepath.Join(vdir, "plugin.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	old := pluginJSSum(t)
	first := strings.Index(string(data), old)
	second := strings.Index(string(data)[first+1:], old)
	if first < 0 || second < 0 {
		t.Fatalf("expected the plugin.js hash twice in %s", p)
	}
	updated := string(data)[:first+1+second] + hex.EncodeToString(sum[:]) + string(data)[first+1+second+len(old):]
	if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	err = run(context.Background(), root, true)
	if err == nil || !strings.Contains(err.Error(), "source snapshot plugin.js digest does not match") {
		t.Fatalf("check error = %v, want a snapshot digest mismatch error", err)
	}
}

// TestSnapshotExtraFile checks that a published source snapshot may not carry
// files its plugin.yaml does not list.
func TestSnapshotExtraFile(t *testing.T) {
	root := buildHello(t)
	p := filepath.Join(root, "plugins/hello-calendar/versions/1.0.0/src/extra.js")
	if err := os.WriteFile(p, []byte("// unlisted"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), root, true)
	if err == nil || !strings.Contains(err.Error(), "is not listed in plugin.yaml") {
		t.Fatalf("check error = %v, want an unlisted snapshot file error", err)
	}
}

// TestEmptyPluginDir checks that a plugin directory with no source and no
// published versions fails the build instead of silently vanishing from the
// index (the old behavior left orphaned root mirrors that -check flagged
// forever).
func TestEmptyPluginDir(t *testing.T) {
	root := buildHello(t)
	// Retire the plugin the wrong way: delete source and versions but leave
	// the directory and its generated mirrors behind.
	if err := os.RemoveAll(filepath.Join(root, "plugins/hello-calendar/src")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "plugins/hello-calendar/versions")); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), root, false)
	if err == nil || !strings.Contains(err.Error(), "no src/plugin.js and no published versions") {
		t.Fatalf("build error = %v, want an empty-plugin-directory error", err)
	}
}
