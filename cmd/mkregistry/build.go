// This file scans a registry root, rebuilds every plugin source directory,
// reviews each package exactly the way the Falco client would, and composes
// the set of generated files. Nothing is written here; main.go decides
// between writing and checking.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"falco/internal/pluginmeta"
	"falco/internal/pluginpkg"
	"falco/internal/pluginrt"
	"falco/internal/pluginstore"
)

// buildResult is what a build produces: the generated files by slash-relative
// path, and the non-blocking review findings worth showing the publisher.
type buildResult struct {
	files    map[string][]byte
	warnings []string
}

// versionEntry is one published version of a plugin, either read from disk
// or freshly built from src/.
type versionEntry struct {
	meta pluginstore.VersionFile
	zip  []byte
	yaml []byte
	// src holds the source snapshot of a freshly built version, by file name.
	src map[string][]byte
	// fresh marks a version this build publishes for the first time.
	fresh bool
}

// engineOnce compiles the sandbox engine at most once per process; building
// several plugins reuses it, and an empty registry never pays for it.
var engineOnce = sync.OnceValues(func() (pluginrt.Engine, error) {
	return pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{})
})

// build scans root and returns every file the tool would generate.
func build(ctx context.Context, root string) (*buildResult, error) {
	res := &buildResult{files: map[string][]byte{}}
	pluginsDir := filepath.Join(root, "plugins")
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		if os.IsNotExist(err) {
			entries = nil
		} else {
			return nil, fmt.Errorf("read plugins directory: %w", err)
		}
	}
	var index pluginstore.Index
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		pluginDir := filepath.Join(pluginsDir, id)
		versions, cand, warns, err := loadPlugin(ctx, pluginDir, id)
		if err != nil {
			return nil, err
		}
		res.warnings = append(res.warnings, warns...)
		if len(versions) == 0 && cand == nil {
			return nil, fmt.Errorf("plugin %s: no src/plugin.js and no published versions; add a source or remove the directory (and its generated mirrors)", id)
		}
		if err := composePlugin(res, id, versions, cand); err != nil {
			return nil, err
		}
		index.Plugins = append(index.Plugins, indexEntry(id, versions))
	}
	sort.Slice(index.Plugins, func(i, j int) bool { return index.Plugins[i].ID < index.Plugins[j].ID })
	data, err := marshalYAML(index)
	if err != nil {
		return nil, err
	}
	res.files["index.yaml"] = data
	return res, nil
}

// loadPlugin reads one plugin directory: its published versions from disk and,
// when src/plugin.js exists, a freshly built candidate. It returns the
// published versions keyed by version, the candidate (nil when there is no
// source), and the candidate's warning findings.
func loadPlugin(ctx context.Context, pluginDir, id string) (map[string]*versionEntry, *versionEntry, []string, error) {
	versions := map[string]*versionEntry{}
	versionsDir := filepath.Join(pluginDir, "versions")
	dirs, err := os.ReadDir(versionsDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, nil, fmt.Errorf("read versions of %s: %w", id, err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		v, err := readPublished(filepath.Join(versionsDir, d.Name()), id)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("plugin %s: %w", id, err)
		}
		if d.Name() != v.meta.Version {
			return nil, nil, nil, fmt.Errorf("plugin %s: version directory %q does not match the version %q in its plugin.yaml", id, d.Name(), v.meta.Version)
		}
		versions[d.Name()] = v
	}
	srcDir := filepath.Join(pluginDir, "src")
	if _, err := os.Stat(filepath.Join(srcDir, "plugin.js")); err != nil {
		if os.IsNotExist(err) {
			return versions, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	cand, warns, err := buildCandidate(ctx, pluginDir, id)
	if err != nil {
		return nil, nil, nil, err
	}
	return versions, cand, warns, nil
}

// readPublished loads one versions/<version>/ directory from disk and verifies
// it against its own plugin.yaml: the version must be a semantic version, the
// zip must match the recorded hash and size and be a package declaring the same
// id and version, and the source snapshot must match the recorded file hashes
// and list exactly the files on disk, including plugin.js itself.
func readPublished(dir, id string) (*versionEntry, error) {
	yamlData, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	parsed, err := pluginstore.ParseVersionFile(yamlData)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", dir, err)
	}
	meta := *parsed
	if !pluginmeta.ValidVersion(meta.Version) {
		return nil, fmt.Errorf("%s: plugin.yaml version %q is not a semantic version", dir, meta.Version)
	}
	zipData, err := os.ReadFile(filepath.Join(dir, "plugin.zip"))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	sum := sha256.Sum256(zipData)
	if hex.EncodeToString(sum[:]) != meta.ZipSHA256 || len(zipData) != meta.Size {
		return nil, fmt.Errorf("%s: plugin.zip does not match the hash recorded in plugin.yaml", dir)
	}
	pkg, err := pluginpkg.Open(zipData)
	if err != nil {
		return nil, fmt.Errorf("%s: plugin.zip is not a valid package: %w", dir, err)
	}
	if pkg.Meta.ID != id || pkg.Meta.Version != meta.Version {
		return nil, fmt.Errorf("%s: plugin.zip declares %s %s, not %s %s", dir, pkg.Meta.ID, pkg.Meta.Version, id, meta.Version)
	}
	if hex.EncodeToString(pkg.Digest[:]) != meta.Digest {
		return nil, fmt.Errorf("%s: plugin.zip plugin.js digest does not match plugin.yaml", dir)
	}
	listed := map[string]bool{}
	for _, f := range meta.Files {
		listed[f.Name] = true
		data, err := os.ReadFile(filepath.Join(dir, "src", filepath.FromSlash(f.Name)))
		if err != nil {
			return nil, fmt.Errorf("%s: source snapshot %s: %w", dir, f.Name, err)
		}
		fileSum := sha256.Sum256(data)
		if hex.EncodeToString(fileSum[:]) != f.SHA256 || len(data) != f.Size {
			return nil, fmt.Errorf("%s: source snapshot %s does not match plugin.yaml", dir, f.Name)
		}
		if f.Name == pluginpkg.PluginFile && f.SHA256 != meta.Digest {
			return nil, fmt.Errorf("%s: source snapshot plugin.js digest does not match plugin.yaml", dir)
		}
	}
	if !listed[pluginpkg.PluginFile] {
		return nil, fmt.Errorf("%s: plugin.yaml does not list plugin.js", dir)
	}
	snapshot, err := os.ReadDir(filepath.Join(dir, "src"))
	if err != nil {
		return nil, fmt.Errorf("%s: read source snapshot: %w", dir, err)
	}
	for _, e := range snapshot {
		if e.IsDir() {
			return nil, fmt.Errorf("%s: source snapshot may not contain directories", dir)
		}
		if !listed[e.Name()] {
			return nil, fmt.Errorf("%s: source snapshot file %s is not listed in plugin.yaml", dir, e.Name())
		}
	}
	return &versionEntry{meta: meta, zip: zipData, yaml: yamlData}, nil
}

// buildCandidate rebuilds one plugin from its src/ directory: it parses the
// frontmatter, packs a deterministic zip, and runs the full package review
// with the sandbox load check. A blocking finding fails the build.
func buildCandidate(ctx context.Context, pluginDir, id string) (*versionEntry, []string, error) {
	srcDir := filepath.Join(pluginDir, "src")
	names, err := sourceNames(srcDir)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	source, err := os.ReadFile(filepath.Join(srcDir, "plugin.js"))
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	meta, err := pluginmeta.Parse(bytes.NewReader(source))
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	if meta.ID != id {
		return nil, nil, fmt.Errorf("plugin %s: the frontmatter id %q does not match the directory name", id, meta.ID)
	}
	files := map[string][]byte{pluginpkg.PluginFile: source}
	src := map[string][]byte{pluginpkg.PluginFile: source}
	for _, name := range names {
		if name == pluginpkg.PluginFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(srcDir, filepath.FromSlash(name)))
		if err != nil {
			return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
		}
		files[name] = data
		src[name] = data
	}
	zipData, err := buildZip(files)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	pkg, err := pluginpkg.Open(zipData)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	eng, err := engineOnce()
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: sandbox engine: %w", id, err)
	}
	env := pluginpkg.Env{
		Load: func(ctx context.Context, code string) error {
			return pluginrt.CheckSource(ctx, eng, code)
		},
		LoadModule: func(ctx context.Context, code, kind string) error {
			return pluginrt.CheckModule(ctx, eng, code, kind)
		},
		// The registry publishes official plugins; nothing is "installed"
		// during a build, so the review sees no existing plugin.
		Lookup: func(ctx context.Context, id string) (pluginpkg.Existing, error) {
			return pluginpkg.Existing{}, nil
		},
	}
	review, err := pluginpkg.Inspect(ctx, pkg, env)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	var warns []string
	var blocks []string
	for _, f := range review.Findings {
		switch f.Severity {
		case pluginpkg.Block:
			blocks = append(blocks, f.Text)
		case pluginpkg.Warn:
			warns = append(warns, fmt.Sprintf("%s %s: %s", id, meta.Version, f.Text))
		}
	}
	if len(blocks) > 0 {
		return nil, nil, fmt.Errorf("plugin %s %s is blocked:\n  - %s", id, meta.Version, strings.Join(blocks, "\n  - "))
	}
	vf, yamlData, err := pluginYAML(meta, pkg, zipData, files)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", id, err)
	}
	return &versionEntry{meta: vf, zip: zipData, yaml: yamlData, src: src, fresh: true}, warns, nil
}

// sourceNames lists the files of a src/ directory, refusing anything that is
// not part of a plugin package: only plugin.js, module.js, the module-<engine>.js
// files of a multi-engine voice plugin and .html card templates may sit there,
// and no subdirectories.
func sourceNames(srcDir string) ([]string, error) {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			return nil, fmt.Errorf("src/ may not contain directories (found %s/)", name)
		}
		if name != pluginpkg.PluginFile && name != pluginpkg.ModuleFile && !pluginpkg.ValidEngineModuleFile(name) && !strings.HasSuffix(name, ".html") {
			return nil, fmt.Errorf("src/ may only contain plugin.js, module.js, module-<engine>.js and card templates (.html); found %s", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// composePlugin merges the published versions with the candidate, enforces
// immutability and version ordering, and adds the plugin's generated files:
// the new version directory and the root mirrors of the latest version.
func composePlugin(res *buildResult, id string, versions map[string]*versionEntry, cand *versionEntry) error {
	if cand != nil {
		if existing, ok := versions[cand.meta.Version]; ok {
			if !sameCode(existing, cand) {
				return fmt.Errorf("plugin %s: version %s is already published with different code; bump the version in src/plugin.js", id, cand.meta.Version)
			}
			if latest := latestVersion(versions); latest != cand.meta.Version {
				return fmt.Errorf("plugin %s: src/ is at version %s but the latest published version is %s; bump the version in src/plugin.js", id, cand.meta.Version, latest)
			}
		} else {
			if latest := latestVersion(versions); latest != "" && pluginmeta.CompareVersions(cand.meta.Version, latest) <= 0 {
				return fmt.Errorf("plugin %s: version %s is not newer than the latest published %s; bump the version in src/plugin.js", id, cand.meta.Version, latest)
			}
			versions[cand.meta.Version] = cand
		}
	}
	ordered := orderedVersions(versions)
	latest := ordered[len(ordered)-1]
	rel := func(elem ...string) string {
		return path.Join(append([]string{"plugins", id}, elem...)...)
	}
	for _, v := range ordered {
		if !v.fresh {
			continue
		}
		vdir := rel("versions", v.meta.Version)
		res.files[vdir+"/plugin.zip"] = v.zip
		res.files[vdir+"/plugin.yaml"] = v.yaml
		for name, data := range v.src {
			res.files[vdir+"/src/"+name] = data
		}
	}
	res.files[rel("plugin.zip")] = latest.zip
	res.files[rel("plugin.yaml")] = latest.yaml
	return nil
}

// sameCode reports whether two version entries carry the same source content:
// the plugin.js digest and every packaged file's name, size and hash. Zip
// bytes are deliberately not compared — compression output differs between Go
// toolchains, while the content is what must stay immutable.
func sameCode(a, b *versionEntry) bool {
	if a.meta.Digest != b.meta.Digest || len(a.meta.Files) != len(b.meta.Files) {
		return false
	}
	for i, f := range a.meta.Files {
		g := b.meta.Files[i]
		if f.Name != g.Name || f.Size != g.Size || f.SHA256 != g.SHA256 {
			return false
		}
	}
	return true
}

// latestVersion returns the highest published version string, or "" when none.
// Versions that compare equal (build metadata is ignored) break the tie by
// string order, so map iteration order cannot change the result.
func latestVersion(versions map[string]*versionEntry) string {
	best := ""
	for v := range versions {
		if best == "" || versionLess(best, v) {
			best = v
		}
	}
	return best
}

// versionLess orders two version strings by semantic version, breaking ties
// (equal precedence, such as build metadata differences) by string order so
// every ordering over them is deterministic.
func versionLess(a, b string) bool {
	if c := pluginmeta.CompareVersions(a, b); c != 0 {
		return c < 0
	}
	return a < b
}

// orderedVersions returns the version entries sorted by semantic version.
func orderedVersions(versions map[string]*versionEntry) []*versionEntry {
	keys := make([]string, 0, len(versions))
	for v := range versions {
		keys = append(keys, v)
	}
	sort.Slice(keys, func(i, j int) bool { return versionLess(keys[i], keys[j]) })
	out := make([]*versionEntry, 0, len(keys))
	for _, k := range keys {
		out = append(out, versions[k])
	}
	return out
}
