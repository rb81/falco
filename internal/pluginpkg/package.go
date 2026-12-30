// Package pluginpkg reads, checks and stages plugin packages that users add
// through the web page. A package is a small zip file holding plugin.js (the
// plugin, starting with its metadata comment) and, for a voice plugin that
// runs in the browser, module.js.
//
// Nothing here installs anything. Open reads a zip without writing to disk and
// without running any code; Inspect builds the review the user sees (who made
// it, what it asks for, what looks risky) and decides whether it may be
// installed at all; Staging holds a reviewed package in memory until the user
// approves or rejects it. A rejected or expired package simply vanishes.
package pluginpkg

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"falco/internal/cards"
	"falco/internal/pluginmeta"
)

const (
	// MaxZipBytes bounds the uploaded zip.
	MaxZipBytes = 8 << 20
	// PluginFile and ModuleFile are the names a flat package may contain;
	// a multi-engine voice plugin carries one module-<engine>.js per engine.
	PluginFile = "plugin.js"
	ModuleFile = "module.js"
	maxEntries = 16
)

// engineModulePattern matches the package file name of one engine's module:
// module-<engine>.js, with the engine id in the shape voice engine ids take.
var engineModulePattern = regexp.MustCompile(`^module-([a-z0-9][a-z0-9_-]{0,63})\.js$`)

// EngineModuleFile returns the package file name of one engine's module.
func EngineModuleFile(engineID string) string { return "module-" + engineID + ".js" }

// ValidEngineModuleFile reports whether name is a module-<engine>.js file name.
func ValidEngineModuleFile(name string) bool { return engineModulePattern.MatchString(name) }

// engineModuleName extracts the engine id from a module-<engine>.js name.
func engineModuleName(name string) (string, bool) {
	m := engineModulePattern.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ErrPackage means the upload is not a usable plugin package. Its text is
// meant for the user and never repeats file contents.
var ErrPackage = errors.New("plugin package")

// Package is a parsed upload. It has not been installed or approved.
type Package struct {
	// Source is plugin.js.
	Source string
	// Module is module.js, or nil.
	Module []byte
	// Modules holds the module-<engine>.js files of a multi-engine voice
	// plugin, by engine id; flat packages leave it nil.
	Modules map[string][]byte
	// Cards holds the card template files (.html) by name; see docs/cards.md.
	Cards map[string][]byte
	// Meta is the parsed metadata of plugin.js.
	Meta *pluginmeta.Metadata
	// Digest is the SHA-256 of plugin.js, the same digest the store records.
	Digest [sha256.Size]byte
	// ZipSize is the size of the uploaded zip.
	ZipSize int
}

// bad builds a user-facing package error.
func bad(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPackage, fmt.Sprintf(format, args...))
}

// Open reads a zip held in memory. It accepts plugin.js, module.js and the
// module-<engine>.js files of a multi-engine voice plugin, either at the top
// or inside one folder that holds everything. It refuses anything else: other
// files, nested folders, links, duplicate names, unsafe names and files that
// expand beyond their limits. The metadata must parse; the checks that need
// the rest of the system happen in Inspect.
func Open(data []byte) (*Package, error) {
	if len(data) > MaxZipBytes {
		return nil, bad("the file is larger than %d MiB", MaxZipBytes>>20)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, bad("this is not a zip file")
	}
	if len(zr.File) == 0 || len(zr.File) > maxEntries {
		return nil, bad("the zip must hold plugin.js (and optionally module.js)")
	}
	prefix, err := commonFolder(zr.File)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	var engineModules map[string][]byte
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || junk(strings.TrimSuffix(f.Name, "/")) {
			continue
		}
		name := strings.TrimPrefix(f.Name, prefix)
		limit := int64(pluginmeta.MaxPluginBytes)
		engineID, isEngineModule := engineModuleName(name)
		switch {
		case name == PluginFile:
		case name == ModuleFile || isEngineModule:
			limit = pluginmeta.MaxVoiceModuleBytes
		default:
			if !pluginmeta.ValidCardFile(name) {
				return nil, bad("the zip holds an unexpected file; only %s, %s, module-<engine>.js and card templates (.html) are allowed", PluginFile, ModuleFile)
			}
			limit = cards.MaxTemplateBytes
		}
		if !f.Mode().IsRegular() {
			return nil, bad("%s is not a regular file", name)
		}
		if _, dup := files[name]; dup {
			return nil, bad("%s appears twice", name)
		}
		b, err := readLimited(f, limit)
		if err != nil {
			return nil, err
		}
		files[name] = b
		if isEngineModule {
			if engineModules == nil {
				engineModules = map[string][]byte{}
			}
			engineModules[engineID] = b
		}
	}
	src, ok := files[PluginFile]
	if !ok {
		return nil, bad("the zip has no %s", PluginFile)
	}
	if bytes.IndexByte(src, 0) >= 0 {
		return nil, bad("%s is not a text file", PluginFile)
	}
	meta, err := pluginmeta.Parse(bytes.NewReader(src))
	if err != nil {
		return nil, bad("%s: %v", PluginFile, strings.TrimPrefix(err.Error(), "plugin: "))
	}
	p := &Package{Source: string(src), Module: files[ModuleFile], Modules: engineModules, Meta: meta, Digest: sha256.Sum256(src), ZipSize: len(data)}
	declared := map[string]bool{}
	for _, f := range meta.CardFiles() {
		declared[f] = true
	}
	for name, b := range files {
		if name == PluginFile || name == ModuleFile {
			continue
		}
		if _, isEngine := engineModuleName(name); isEngine {
			continue
		}
		if !declared[name] {
			return nil, bad("%s is in the zip but no card in the metadata uses it", name)
		}
		if p.Cards == nil {
			p.Cards = map[string][]byte{}
		}
		p.Cards[name] = b
	}
	return p, nil
}

// InstallFiles returns the extra files an install stores with the plugin:
// the flat module as module.js, each engine's module as module-<engine>.js,
// and the card templates by name. Every install path (zip upload, store
// download, store update) builds its file map with this one method, so a
// package can never be reviewed with files that the install then drops.
func (p *Package) InstallFiles() map[string][]byte {
	files := map[string][]byte{}
	if p.Module != nil {
		files[ModuleFile] = p.Module
	}
	for id, b := range p.Modules {
		files[EngineModuleFile(id)] = b
	}
	for name, b := range p.Cards {
		files[name] = b
	}
	return files
}

// commonFolder returns "dir/" when every file lives inside the same single
// folder (a common result of zipping a folder) and "" when every file is at the
// top. Unsafe names, nested folders and mixed layouts are refused.
func commonFolder(files []*zip.File) (string, error) {
	prefix, seen := "", false
	for _, f := range files {
		n := f.Name
		if n == "" || strings.ContainsAny(n, "\\\x00:") || strings.HasPrefix(n, "/") {
			return "", bad("the zip holds an unsafe file name")
		}
		clean := strings.TrimSuffix(n, "/")
		parts := strings.Split(clean, "/")
		for _, p := range parts {
			if p == "" || p == "." || p == ".." {
				return "", bad("the zip holds an unsafe file name")
			}
		}
		dirs := parts[:len(parts)-1]
		if f.FileInfo().IsDir() {
			dirs = parts
		}
		if len(dirs) > 1 && !junk(clean) {
			return "", bad("the zip holds nested folders")
		}
		if f.FileInfo().IsDir() || junk(clean) {
			continue
		}
		dir := ""
		if len(dirs) == 1 {
			dir = dirs[0] + "/"
		}
		if seen && dir != prefix {
			return "", bad("the zip mixes files at the top with files in a folder")
		}
		prefix, seen = dir, true
	}
	return prefix, nil
}

// junk reports the files macOS adds to a zip, which carry no plugin data.
func junk(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store"
}

// readLimited reads one zip entry, refusing it when it is larger than limit
// either as declared or as actually inflated, so a zip bomb never grows.
func readLimited(f *zip.File, limit int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, bad("%s is larger than %d KiB", path.Base(f.Name), limit>>10)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, bad("%s cannot be read", path.Base(f.Name))
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, bad("%s cannot be read", path.Base(f.Name))
	}
	if int64(len(b)) > limit || uint64(len(b)) != f.UncompressedSize64 {
		return nil, bad("%s does not match its declared size", path.Base(f.Name))
	}
	return b, nil
}
