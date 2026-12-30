// This file moves an existing install from the four single-engine local voice
// plugins to the consolidated local voice plugins at startup: it installs the
// new plugin for every kind the user had, moves the downloaded model caches
// into the new engine folders (the pins are identical, so complete downloads
// keep working and partial ones resume) and clears voice choices and mirrors
// that name a retired plugin. The mapping lives in internal/bundled, so this
// file names no plugin (see docs/architecture-rules.md). Running it at every
// start is safe: it does nothing once no retired plugin is installed.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/voice"
)

// migrateVoicePlugins runs the local-voice consolidation for an existing
// install. It must run before the retired plugins are removed: it detects them
// to know which consolidated plugins to install.
func migrateVoicePlugins(ctx context.Context, store *plugins.Store, catalog *bundled.Catalog, prefs *voice.PrefsStore, cacheRoot string) error {
	needed := map[string]bool{}
	for _, m := range bundled.RetiredVoiceEngines {
		if _, err := store.Latest(ctx, m.Old); err == nil {
			needed[m.Plugin] = true
		} else if !errors.Is(err, plugins.ErrNotFound) {
			return fmt.Errorf("check retired voice plugin: %w", err)
		}
	}
	// Install the consolidated plugins; installing creates their default
	// instances with the engine setting chosen.
	for id := range needed {
		if err := catalog.Install(ctx, id); err != nil {
			return fmt.Errorf("install consolidated voice plugin: %w", err)
		}
	}
	// Move every retired plugin's downloaded models into its engine's folder,
	// whether or not the retired plugin is still installed: a user who
	// uninstalled it before upgrading still has models on disk that no route
	// could remove afterwards.
	for _, m := range bundled.RetiredVoiceEngines {
		if err := moveVoiceCache(cacheRoot, m.Old, m.Plugin, m.Engine); err != nil {
			return fmt.Errorf("move voice cache: %w", err)
		}
	}
	// Clear choices and mirrors that name a retired plugin. Mirrors are
	// normalized first, so a legacy bare key that named a retired plugin's
	// source is caught under its full name.
	p, err := prefs.Get(ctx)
	if err != nil {
		return fmt.Errorf("read voice preferences: %w", err)
	}
	list, err := store.ListPlugins(ctx, voice.Adapter)
	if err != nil {
		return fmt.Errorf("list voice plugins: %w", err)
	}
	retired := map[string]bool{}
	for _, m := range bundled.RetiredVoiceEngines {
		retired[m.Old] = true
	}
	changed := false
	if retired[p.TTSPlugin] {
		p.TTSPlugin, p.TTSVoice = "", ""
		changed = true
	}
	if retired[p.STTPlugin] {
		p.STTPlugin = ""
		// Voice mode needs a recognition plugin; with the retired one gone it
		// cannot start, so turn it off rather than leave a microphone that
		// cannot work. The settings page offers the consolidated plugin.
		p.Enabled = false
		changed = true
	}
	overrides := voice.NormalizeOverrides(list, p.Overrides)
	for k := range overrides {
		if retired[strings.SplitN(k, "/", 2)[0]] {
			delete(overrides, k)
			changed = true
		}
	}
	p.Overrides = overrides
	if !changed {
		return nil
	}
	if err := prefs.Save(ctx, p); err != nil {
		return fmt.Errorf("clear voice preferences: %w", err)
	}
	return nil
}

// moveVoiceCache moves one retired plugin's downloaded models into the engine
// folder of its consolidated plugin. The old cache lies at
// <root>/<old>/<version>/<path>, the new at
// <root>/<plugin>/<engine>/<version>/<path>; the pinned files and the version
// segment are identical, so complete downloads keep working and partial ones
// resume. Files the target already has are kept; only missing ones move.
func moveVoiceCache(root, oldPlugin, newPlugin, engine string) error {
	oldDir := filepath.Join(root, oldPlugin)
	if _, err := os.Stat(oldDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // nothing cached
		}
		// Any other error (a file where a directory should be, a permission
		// problem) must surface: treating it as "nothing cached" would skip
		// the move silently and strand the user's downloads.
		return err
	}
	newDir := filepath.Join(root, newPlugin, engine)
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		return err
	}
	versions, err := os.ReadDir(oldDir)
	if err != nil {
		return err
	}
	for _, v := range versions {
		if !v.IsDir() {
			continue
		}
		src, dst := filepath.Join(oldDir, v.Name()), filepath.Join(newDir, v.Name())
		if _, err := os.Stat(dst); err == nil {
			if err := moveMissing(src, dst); err != nil {
				return err
			}
		} else if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	// Remove the retired folder once nothing is left in it. Files the target
	// already had stay behind as duplicates and keep the folder non-empty.
	if left, err := os.ReadDir(oldDir); err == nil && len(left) == 0 {
		_ = os.Remove(oldDir)
	}
	return nil
}

// moveMissing moves the entries of src that dst lacks, recursing into
// directories both sides have. Entries dst already has are left in place.
func moveMissing(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if _, err := os.Stat(d); err == nil {
			if e.IsDir() {
				if err := moveMissing(s, d); err != nil {
					return err
				}
			}
			continue
		}
		if err := os.Rename(s, d); err != nil {
			return err
		}
	}
	return nil
}
