// This file lets the store hold plugins that users add themselves. These
// plugins are stored in the database like official ones, together with any
// extra files (a voice plugin's browser module), and every install and removal
// is written to an append-only event log. The package checks and the user's
// approval happen before this code runs; see the pluginpkg package.
package plugins

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	"falco/internal/cards"
	"falco/internal/pluginmeta"
)

// ThirdPartyInput is a plugin the user added: its main source and any extra
// files, already reviewed and approved.
type ThirdPartyInput struct {
	Source string
	// Files maps a file name to its bytes. Names use lowercase letters,
	// digits, dots, dashes and underscores.
	Files map[string][]byte
}

// filePattern limits the names of extra plugin files; maxPluginFileBytes
// mirrors the database check.
var filePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

const maxPluginFileBytes = 4 << 20

// InstallThirdParty stores a plugin the user added and approved. It never
// takes the id of an official plugin, and it only accepts a newer version of a
// third-party plugin that is already installed.
func (s *Store) InstallThirdParty(ctx context.Context, in ThirdPartyInput) (Plugin, error) {
	if err := validatePluginFiles(in.Files); err != nil {
		return Plugin{}, err
	}
	return s.install(ctx, in.Source, OriginUser, in.Files)
}

// validatePluginFiles checks the extra files of a package: allowed names and
// the per-file size bound.
func validatePluginFiles(files map[string][]byte) error {
	for name, b := range files {
		if !filePattern.MatchString(name) || len(b) > maxPluginFileBytes {
			return fmt.Errorf("%w: file %q is not allowed", ErrInvalid, name)
		}
	}
	return nil
}

// File returns an extra file of the newest installed version of a plugin.
func (s *Store) File(ctx context.Context, pluginID, name string) ([]byte, bool, error) {
	p, err := s.Latest(ctx, pluginID)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return s.FileOf(ctx, pluginID, p.Version, name)
}

// FileOf returns an extra file of one specific installed version of a plugin.
func (s *Store) FileOf(ctx context.Context, pluginID, version, name string) ([]byte, bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT content FROM plugin_files WHERE plugin_id = ? AND version = ? AND name = ?`,
		pluginID, version, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read plugin file: %w", err)
	}
	return b, true, nil
}

// execer is the part of a database or transaction that recordEvent needs.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// recordEvent appends to the plugin event log, which is never edited or
// erased. Callers run it inside the transaction that changes the plugin, so a
// change and its record succeed or fail together.
func recordEvent(ctx context.Context, ex execer, id, version string, digest []byte, action string, builtIn bool) error {
	origin := "third_party"
	if builtIn {
		origin = "official"
	}
	var d any
	if len(digest) == 32 {
		d = digest
	}
	_, err := ex.ExecContext(ctx, `INSERT INTO plugin_events(at, plugin_id, version, digest, action, origin) VALUES (?, ?, ?, ?, ?, ?)`,
		time.Now().UTC().Format(time.RFC3339Nano), id, version, d, action, origin)
	if err != nil {
		return fmt.Errorf("record plugin event: %w", err)
	}
	return nil
}

// checkOrigin keeps official and user-added plugins apart. A user-added plugin
// may not take the id of an official one and may only move an installed one to
// a newer version; an official plugin may not replace one the user added, and
// a registry install may not move any install backwards either. The comparison
// runs against the highest installed semantic version, not the most recently
// written row. The caller holds the store lock.
func (s *Store) checkOrigin(ctx context.Context, meta *pluginmeta.Metadata, origin string) error {
	builtIn := origin != OriginUser
	rows, err := s.db.QueryContext(ctx, `SELECT version, built_in FROM plugins WHERE id = ?`, meta.ID)
	if err != nil {
		return fmt.Errorf("check existing plugin: %w", err)
	}
	defer rows.Close()
	best := ""
	var existingBuiltIn bool
	for rows.Next() {
		var v string
		var bi bool
		if err := rows.Scan(&v, &bi); err != nil {
			return fmt.Errorf("check existing plugin: %w", err)
		}
		if best == "" || versionGreater(v, best) {
			best, existingBuiltIn = v, bi
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check existing plugin: %w", err)
	}
	if best == "" {
		return nil
	}
	if existingBuiltIn != builtIn {
		return fmt.Errorf("%w: a plugin with the id %q is already installed from another source", ErrConflict, meta.ID)
	}
	if origin != OriginBundled && pluginmeta.CompareVersions(meta.Version, best) < 0 {
		return fmt.Errorf("%w: version %s is older than the installed version %s", ErrConflict, meta.Version, best)
	}
	return nil
}

// checkCardFiles requires every card template the metadata declares to be
// among the files and to pass the card rules, so a plugin can never be stored
// with a template that would later fail.
func checkCardFiles(meta *pluginmeta.Metadata, files map[string][]byte) error {
	for _, c := range meta.Cards {
		b, ok := files[c.File]
		if !ok {
			return fmt.Errorf("card %q: file %s is missing", c.Name, c.File)
		}
		if _, err := cards.Lint(string(b)); err != nil {
			return fmt.Errorf("card %q: %v", c.Name, err)
		}
	}
	return nil
}

// checkModuleFiles requires every browser module a voice plugin pins to be
// among the files, with the size and hash the pin declares, so a plugin can
// never be stored with a module that would fail to load later. It applies to
// plugins installed from files (user uploads and registry downloads); bundled
// plugins serve their modules from the catalog instead and pass no files.
func checkModuleFiles(meta *pluginmeta.Metadata, files map[string][]byte, origin string) error {
	if origin == OriginBundled || meta.Voice == nil {
		return nil
	}
	pins := map[string]pluginmeta.VoiceFile{}
	if meta.Voice.Module != (pluginmeta.VoiceFile{}) {
		pins["module.js"] = meta.Voice.Module
	}
	for _, e := range meta.Voice.Engines {
		if e.Module != (pluginmeta.VoiceFile{}) {
			pins["module-"+e.ID+".js"] = e.Module
		}
	}
	for name, pin := range pins {
		b, ok := files[name]
		if !ok {
			return fmt.Errorf("voice module %s is missing", name)
		}
		sum := sha256.Sum256(b)
		if int64(len(b)) != pin.Size || hex.EncodeToString(sum[:]) != pin.SHA256 {
			return fmt.Errorf("voice module %s does not match its pinned hash", name)
		}
	}
	return nil
}

// PluginTemplate returns a card template of the exact plugin version the
// instance that replied is running (a newer version may be installed but not
// yet applied), so the cards package can fill the cards that plugin returns.
// ok is false when the plugin, version or template is unknown.
func (s *Store) PluginTemplate(ctx context.Context, pluginID, version, name string) (cards.PluginTemplate, bool, error) {
	p, err := s.GetPlugin(ctx, pluginID, version)
	if errors.Is(err, ErrNotFound) {
		return cards.PluginTemplate{}, false, nil
	}
	if err != nil {
		return cards.PluginTemplate{}, false, err
	}
	for _, c := range p.Meta.Cards {
		if c.Name != name {
			continue
		}
		b, ok, err := s.FileOf(ctx, pluginID, version, c.File)
		if err != nil || !ok {
			return cards.PluginTemplate{}, false, err
		}
		return cards.PluginTemplate{HTML: string(b), Height: c.Height, Plugin: p.Meta.Name}, true, nil
	}
	return cards.PluginTemplate{}, false, nil
}
