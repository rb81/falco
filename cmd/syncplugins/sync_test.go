// This file tests the sync tool against fake falco and falco-plugins
// repositories built in temporary directories, with real git commits so the
// pin behavior is exercised end to end.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pluginFixture is a minimal valid plugin source with the given id.
func pluginFixture(id string) string {
	return "/*\n---\nid: " + id + "\nname: " + id + "\nversion: 1.0.0\nadapter: files\n" +
		"purpose: Test fixture.\nauthor: Tester\npublished: \"2026-12-30\"\npermissions: {}\n---\n*/\nexport default {};\n"
}

// gitCmd runs git in dir with a test identity.
func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.email=test@example.com", "-c", "user.name=Test"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// makeRegistry builds a fake falco-plugins checkout: one src directory per
// plugin (id -> file name -> content), committed so the pin is real.
func makeRegistry(t *testing.T, plugins map[string]map[string]string) (root, head string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root = t.TempDir()
	for id, files := range plugins {
		dir := filepath.Join(root, "plugins", id, "src")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitCmd(t, root, "init", "-q")
	gitCmd(t, root, "add", "-A")
	gitCmd(t, root, "commit", "-q", "-m", "fixture")
	head = gitCmd(t, root, "rev-parse", "HEAD")
	return root, head
}

// makeFalco builds a fake falco root with the manifest naming the given
// plugins and an empty internal/bundled directory.
func makeFalco(t *testing.T, plugins ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, bundledDir), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := manifestHeader + "pin: \nplugins: " + strings.Join(plugins, " ") + "\nfiles: \n"
	if err := os.WriteFile(filepath.Join(root, manifestName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// readManifestAt loads the manifest of a fake falco root.
func readManifestAt(t *testing.T, falcoRoot string) *manifest {
	t.Helper()
	m, err := readManifest(falcoRoot)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// mustTracked returns the git-tracked file set of a fake registry checkout.
func mustTracked(t *testing.T, root string) map[string]bool {
	t.Helper()
	tracked, err := trackedFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	return tracked
}

// TestSyncWritesCopiesAndManifest checks the mapping (plugin.js becomes
// <id>.js, other files keep their names), the pin and the file list.
func TestSyncWritesCopiesAndManifest(t *testing.T) {
	root, head := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha"), "module-x.js": "// module\n"},
		"beta":  {"plugin.js": pluginFixture("beta")},
	})
	falco := makeFalco(t, "alpha", "beta")
	m := readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"alpha.js":    pluginFixture("alpha"),
		"module-x.js": "// module\n",
		"beta.js":     pluginFixture("beta"),
	} {
		data, err := os.ReadFile(filepath.Join(falco, bundledDir, name))
		if err != nil || string(data) != want {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
	}
	m = readManifestAt(t, falco)
	if m.pin != head {
		t.Errorf("pin %q, want %q", m.pin, head)
	}
	if strings.Join(m.files, " ") != "alpha.js beta.js module-x.js" {
		t.Errorf("files %v", m.files)
	}
	if err := checkCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Errorf("check after sync: %v", err)
	}
}

// TestCheckFailsOnDrift checks that editing a synced copy fails the check.
func TestCheckFailsOnDrift(t *testing.T) {
	root, head := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	falco := makeFalco(t, "alpha")
	m := readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(falco, bundledDir, "alpha.js"), []byte("// edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkCopies(falco, root, readManifestAt(t, falco), head, mustTracked(t, root)); err == nil {
		t.Error("drifted copy passed the check")
	}
}

// TestCheckAgainstLatestCommit checks that the check compares the copies
// with the checkout's current state, not with the recorded pin: a newer
// commit that changed no source still passes (the pin is bookkeeping), while
// one that changed a source fails even though the pin is untouched.
func TestCheckAgainstLatestCommit(t *testing.T) {
	root, head := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	falco := makeFalco(t, "alpha")
	m := readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	// A docs-only commit moves HEAD away from the pin: the copies still
	// match, so the check passes with a note.
	if err := os.WriteFile(filepath.Join(root, "NOTES.md"), []byte("docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, root, "add", "-A")
	gitCmd(t, root, "commit", "-q", "-m", "docs")
	docsHead := gitCmd(t, root, "rev-parse", "HEAD")
	if err := checkCopies(falco, root, readManifestAt(t, falco), docsHead, mustTracked(t, root)); err != nil {
		t.Errorf("docs-only commit failed the check: %v", err)
	}
	// A source commit without a sync fails, pin or no pin.
	if err := os.WriteFile(filepath.Join(root, "plugins", "alpha", "src", "plugin.js"), []byte("// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, root, "add", "-A")
	gitCmd(t, root, "commit", "-q", "-m", "source change")
	srcHead := gitCmd(t, root, "rev-parse", "HEAD")
	if err := checkCopies(falco, root, readManifestAt(t, falco), srcHead, mustTracked(t, root)); err == nil {
		t.Error("unsynced source change passed the check")
	}
}

// TestSyncRefusesDirtyTree checks that uncommitted changes in the
// falco-plugins checkout are refused, so a false pin cannot be recorded.
// run() calls cleanHead before syncing or checking, so this is the gate.
func TestSyncRefusesDirtyTree(t *testing.T) {
	root, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	if err := os.WriteFile(filepath.Join(root, "plugins", "alpha", "src", "plugin.js"), []byte("// dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := checkoutHead(root); err == nil {
		t.Error("dirty checkout accepted")
	}
}

// TestSyncRemovesStaleFiles checks that a file no longer produced by the
// checkout is deleted from internal/bundled and dropped from the manifest.
func TestSyncRemovesStaleFiles(t *testing.T) {
	root, head := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha"), "module-old.js": "// old\n"},
	})
	falco := makeFalco(t, "alpha")
	m := readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	// Remove the file upstream and commit, then sync again.
	if err := os.Remove(filepath.Join(root, "plugins", "alpha", "src", "module-old.js")); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, root, "add", "-A")
	gitCmd(t, root, "commit", "-q", "-m", "drop module-old.js")
	head2 := gitCmd(t, root, "rev-parse", "HEAD")
	m = readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head2, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(falco, bundledDir, "module-old.js")); !os.IsNotExist(err) {
		t.Error("stale file was not removed")
	}
	if strings.Join(readManifestAt(t, falco).files, " ") != "alpha.js" {
		t.Errorf("files %v", readManifestAt(t, falco).files)
	}
}

// TestCheckFromArchive checks that the check mode accepts a plain directory
// that is not a git repository (a `git archive` extraction, which CI uses):
// its content is the committed state by construction, so the copies are
// compared against it directly.
func TestCheckFromArchive(t *testing.T) {
	root, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	falco := makeFalco(t, "alpha")
	m := readManifestAt(t, falco)
	head, err := checkoutHead(root)
	if err != nil || head == "" {
		t.Fatalf("checkoutHead: %v, %q", err, head)
	}
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	// Copy the sources to a plain directory without .git, as `git archive`
	// would produce, and check against it.
	plain := t.TempDir()
	if err := os.MkdirAll(filepath.Join(plain, "plugins", "alpha", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "plugins", "alpha", "src", "plugin.js"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "plugins", "alpha", "src", "plugin.js"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if head, err := checkoutHead(plain); err != nil || head != "" {
		t.Fatalf("plain directory head: %v, %q", err, head)
	}
	if err := checkCopies(falco, plain, readManifestAt(t, falco), "", nil); err != nil {
		t.Errorf("check from a plain directory: %v", err)
	}
	// Syncing from a plain directory is refused: the pin must record a commit.
	if err := syncCopies(falco, plain, readManifestAt(t, falco), "", nil); err == nil {
		t.Error("sync from a plain directory accepted")
	}
}

// TestComputeErrors checks the mapping refusals: a missing plugin.js, a
// frontmatter id that does not match the directory, and two plugins that
// would write the same target file.
func TestComputeErrors(t *testing.T) {
	root, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
		"beta":  {"plugin.js": pluginFixture("gamma")}, // id mismatch
		"gamma": {"module-x.js": "// no plugin.js\n"},
	})
	if _, err := compute(root, []string{"beta"}, nil); err == nil {
		t.Error("id mismatch accepted")
	}
	if _, err := compute(root, []string{"gamma"}, nil); err == nil {
		t.Error("missing plugin.js accepted")
	}
	root2, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha"), "module-shared.js": "// a\n"},
		"beta":  {"plugin.js": pluginFixture("beta"), "module-shared.js": "// b\n"},
	})
	if _, err := compute(root2, []string{"alpha", "beta"}, nil); err == nil {
		t.Error("duplicate target file accepted")
	}
}

// TestComputeRefusesUnallowlistedFile checks that a source file outside the
// package allowlist (the same names the registry builder accepts) fails the
// sync instead of being copied into internal/bundled.
func TestComputeRefusesUnallowlistedFile(t *testing.T) {
	root, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha"), "notes.txt": "not a package file\n"},
	})
	if _, err := compute(root, []string{"alpha"}, nil); err == nil ||
		!strings.Contains(err.Error(), "may only contain") {
		t.Errorf("compute error = %v, want an allowlist error", err)
	}
}

// TestComputeRefusesUntrackedFile checks that a gitignored source file cannot
// be synced under a pin that does not contain it: the checkout stays clean
// (ignored files do not show in git status), so the tracked-set check is what
// catches it.
func TestComputeRefusesUntrackedFile(t *testing.T) {
	root, _ := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("plugins/alpha/src/module-evil.js\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, root, "add", ".gitignore")
	gitCmd(t, root, "commit", "-q", "-m", "ignore evil module")
	if err := os.WriteFile(filepath.Join(root, "plugins", "alpha", "src", "module-evil.js"), []byte("// evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := checkoutHead(root); err != nil {
		t.Fatalf("ignored file made the checkout dirty: %v", err)
	}
	if _, err := compute(root, []string{"alpha"}, mustTracked(t, root)); err == nil ||
		!strings.Contains(err.Error(), "is not committed") {
		t.Errorf("compute error = %v, want a not-committed error", err)
	}
}

// TestCheckFailsOnExtraBundledFile checks that -check enumerates
// internal/bundled: a file outside the synced set fails, while hand-written
// Go files and the manifest are allowed.
func TestCheckFailsOnExtraBundledFile(t *testing.T) {
	root, head := makeRegistry(t, map[string]map[string]string{
		"alpha": {"plugin.js": pluginFixture("alpha")},
	})
	falco := makeFalco(t, "alpha")
	m := readManifestAt(t, falco)
	if err := syncCopies(falco, root, m, head, mustTracked(t, root)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(falco, bundledDir, "rogue.js"), []byte("// rogue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkCopies(falco, root, readManifestAt(t, falco), head, mustTracked(t, root)); err == nil ||
		!strings.Contains(err.Error(), "is not part of the sync") {
		t.Errorf("check error = %v, want an extra-file error", err)
	}
	if err := os.Remove(filepath.Join(falco, bundledDir, "rogue.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(falco, bundledDir, "helper.go"), []byte("package bundled\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkCopies(falco, root, readManifestAt(t, falco), head, mustTracked(t, root)); err != nil {
		t.Errorf("hand-written Go file failed the check: %v", err)
	}
}
