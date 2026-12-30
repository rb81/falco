// This file is the on-disk cache of voice model files. Files live under the
// app data directory as <plugin>/<version>/<path> for a flat plugin and
// <plugin>/<engine>/<version>/<path> for one engine of a multi-engine plugin,
// but only paths a plugin has pinned in its metadata are ever read or
// written, so a request can never reach any other file. A file is hash-checked
// when it is downloaded and again the first time it is served after the
// process starts or the file changes, so a damaged or swapped file is never
// handed to the browser.
//
// Why disk and not the browser's storage: the sandboxed page has an opaque
// origin, which gets no lasting storage, and keeping the files here keeps the
// page's network access to this server alone.
package voice

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"falco/internal/pluginmeta"
)

// ErrNotFound means the file is not pinned by the plugin or is not cached.
var ErrNotFound = errors.New("voice: file not found")

// Files manages the cache directory.
type Files struct {
	root string
	mu   sync.Mutex
	ok   map[string]stamp
}

// stamp remembers that a file with this size and time passed its hash check.
type stamp struct {
	size int64
	mod  time.Time
}

// NewFiles creates a cache rooted at dir. The directory is created on demand.
func NewFiles(dir string) *Files { return &Files{root: dir, ok: map[string]stamp{}} }

// Pinned returns the files of every source. Paths are unique across sources
// (the metadata check enforces it).
func Pinned(sources []pluginmeta.VoiceSource) []pluginmeta.VoiceFile {
	var all []pluginmeta.VoiceFile
	for _, s := range sources {
		all = append(all, s.Files...)
	}
	return all
}

// dir is the folder of one model version. Flat plugins cache under
// <plugin>/<version>, multi-engine plugins under <plugin>/<engine>/<version>.
// All parts were validated as identifiers by the plugin metadata, so they
// hold no separators.
func (f *Files) dir(pluginID string, m Model) string {
	parts := []string{f.root, pluginID}
	if m.Engine != "" {
		parts = append(parts, m.Engine)
	}
	return filepath.Join(append(parts, m.Version)...)
}

// path returns the cache path of a pinned file, or ErrNotFound.
func (f *Files) path(pluginID string, m Model, rel string) (string, pluginmeta.VoiceFile, error) {
	if !idPattern.MatchString(pluginID) {
		return "", pluginmeta.VoiceFile{}, ErrNotFound
	}
	for _, pin := range Pinned(m.Sources) {
		if pin.Path == rel {
			return filepath.Join(f.dir(pluginID, m), filepath.FromSlash(pin.Path)), pin, nil
		}
	}
	return "", pluginmeta.VoiceFile{}, ErrNotFound
}

// Open returns a cached, hash-verified file for serving. The caller closes it.
func (f *Files) Open(pluginID string, m Model, rel string) (*os.File, os.FileInfo, error) {
	p, pin, err := f.path(pluginID, m, rel)
	if err != nil {
		return nil, nil, err
	}
	file, err := os.Open(p)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != pin.Size {
		file.Close()
		return nil, nil, ErrNotFound
	}
	f.mu.Lock()
	known := f.ok[p]
	f.mu.Unlock()
	if known.size != info.Size() || !known.mod.Equal(info.ModTime()) {
		if err := verifyReader(file, pin); err != nil {
			file.Close()
			return nil, nil, fmt.Errorf("voice: cached file %s failed verification: %w", rel, ErrNotFound)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			file.Close()
			return nil, nil, err
		}
		f.mu.Lock()
		f.ok[p] = stamp{info.Size(), info.ModTime()}
		f.mu.Unlock()
	}
	return file, info, nil
}

// verifyReader checks that r holds exactly the pinned size and SHA-256.
func verifyReader(r io.Reader, pin pluginmeta.VoiceFile) error {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, pin.Size+1))
	if err != nil {
		return err
	}
	if n != pin.Size || hex.EncodeToString(h.Sum(nil)) != pin.SHA256 {
		return errors.New("size or hash mismatch")
	}
	return nil
}

// Present counts the pinned files that exist with the pinned size, and their
// total bytes. It is a cheap check for the settings page; serving verifies
// the hash.
func (f *Files) Present(pluginID string, m Model) (files int, bytes int64) {
	for _, pin := range Pinned(m.Sources) {
		p, _, err := f.path(pluginID, m, pin.Path)
		if err != nil {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() == pin.Size {
			files++
			bytes += info.Size()
		}
	}
	return files, bytes
}

// Delete removes everything cached for one model, every version: the whole
// plugin directory for a flat plugin, the engine directory for one engine of
// a multi-engine plugin.
func (f *Files) Delete(pluginID string, m Model) error {
	if !idPattern.MatchString(pluginID) || m.Engine != "" && !idPattern.MatchString(m.Engine) {
		return ErrNotFound
	}
	f.mu.Lock()
	f.ok = map[string]stamp{}
	f.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(f.root, pluginID, m.Engine)); err != nil {
		return fmt.Errorf("delete cached voice files: %w", err)
	}
	return nil
}

// pruneOldVersions removes the cached versions of one model other than keep.
func (f *Files) pruneOldVersions(pluginID string, m Model) {
	dir := filepath.Join(f.root, pluginID, m.Engine)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != m.Version {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}
