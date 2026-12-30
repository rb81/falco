// This file is the catalog of plugins that ship with Falco. It is the one
// place that knows which plugins are bundled, which of them are part of the
// default setup (installed on first start and not removable) and which default
// instances they bring. Everything else in the core treats these plugins like
// any other: it finds them through their adapter, never by name.
package bundled

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// Seed is a default instance created when its plugin is installed. It is only
// created when missing, so the user's later changes are kept.
type Seed struct {
	InstanceID string
	Name       string
	Settings   map[string]any
	// RecommendedTools names the tools of this instance that a UI may offer
	// for one-click approval. Other tools stay denied until reviewed.
	RecommendedTools []string
}

// Entry is one bundled plugin.
type Entry struct {
	Source string
	// Protected plugins are installed on every start, also on existing databases,
	// and cannot be uninstalled. All others are offered in the catalog and
	// installed on request.
	Protected bool
	Seeds     []Seed
	// Module is the browser module of a flat voice plugin, served by the host
	// after it is checked against the hash in the plugin's metadata.
	Module []byte
	// EngineModules holds the browser modules of a multi-engine voice plugin,
	// keyed by engine id. Engines may share one module's bytes.
	EngineModules map[string][]byte
	// Files are extra files stored with the plugin, such as card templates.
	Files map[string][]byte
}

// entries lists every bundled plugin.
func entries() []Entry {
	return []Entry{
		{Source: OpenAICompatible, Protected: true},
		{Source: MCP, Protected: true, Seeds: []Seed{{
			InstanceID: "exa", Name: "Exa",
			Settings: map[string]any{"server_url": "https://mcp.exa.ai/mcp"},
			// The search and fetch tools are read-only. Exa's agent tools are
			// billable and are never suggested.
			RecommendedTools: []string{"web_search_exa", "web_fetch_exa"},
		}}},
		{Source: CalDAV, Files: CalDAVFiles()},
		{Source: WebScraper},
		{Source: WebDAVFiles},
		{Source: SFTPFiles},
		{Source: SMTP},
		{Source: IMAP},
		// The consolidated local voice plugins: one speaking and one listening
		// plugin, each with its engines inside. Their seeds set the engine
		// setting explicitly; Moonshine is listed first and seeded because it
		// was the recommended recognition model before the consolidation.
		{Source: TTSLocal, EngineModules: map[string][]byte{"kokoro": ttsLocalKokoroModule, "heart": ttsLocalHeartModule},
			Seeds: []Seed{{InstanceID: "tts-local", Name: "Text to speech", Settings: map[string]any{"engine": "kokoro"}}}},
		{Source: STTLocal, EngineModules: map[string][]byte{"moonshine": sttLocalMoonshineModule, "whisper": sttLocalWhisperModule},
			Seeds: []Seed{{InstanceID: "stt-local", Name: "Speech recognition", Settings: map[string]any{"engine": "moonshine"}}}},
	}
}

// Offer describes a bundled plugin for the catalog page.
type Offer struct {
	ID        string
	Name      string
	Version   string
	Adapter   string
	Purpose   string
	Protected bool
	Installed bool
	Author    string
	AuthorURL string
	Published string
	Licence   string
}

// Catalog installs, upgrades and offers the bundled plugins in a store.
type Catalog struct {
	store   *plugins.Store
	entries []Entry
	metas   []*pluginmeta.Metadata
}

// NewCatalog reads the metadata of every bundled plugin.
func NewCatalog(store *plugins.Store) (*Catalog, error) {
	c := &Catalog{store: store, entries: entries()}
	for _, e := range c.entries {
		m, err := pluginmeta.Parse(strings.NewReader(e.Source))
		if err != nil {
			return nil, fmt.Errorf("bundled plugin: %w", err)
		}
		c.metas = append(c.metas, m)
		if e.Protected {
			store.Protect(m.ID)
		}
	}
	return c, nil
}

// Sync runs at every start. It installs the default plugins, brings every
// installed bundled plugin to its bundled version and creates missing default
// instances. Plugins the user has not installed, or has uninstalled, are left
// alone.
func (c *Catalog) Sync(ctx context.Context) error {
	for i, e := range c.entries {
		m := c.metas[i]
		if !e.Protected {
			if _, err := c.store.Latest(ctx, m.ID); errors.Is(err, plugins.ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
		}
		if err := c.install(ctx, i); err != nil {
			return err
		}
	}
	return nil
}

// install stores the bundled version of entry i, moves instances to it where
// their approval still applies and creates the default instances. When the
// store already holds a newer version of the plugin — installed from the
// official registry — the bundled source is skipped so startup never
// downgrades it.
func (c *Catalog) install(ctx context.Context, i int) error {
	e, m := c.entries[i], c.metas[i]
	if latest, err := c.store.Latest(ctx, m.ID); err == nil && pluginmeta.CompareVersions(latest.Version, m.Version) > 0 {
		return nil
	}
	p, err := c.store.InstallBuiltInFiles(ctx, e.Source, e.Files)
	if err != nil {
		return fmt.Errorf("install plugin %s: %w", m.ID, err)
	}
	if err := c.store.UpgradeInstances(ctx, p.ID, p.Version); err != nil {
		return fmt.Errorf("upgrade instances of %s: %w", p.ID, err)
	}
	for _, s := range e.Seeds {
		if _, err := c.store.GetInstance(ctx, s.InstanceID); err == nil {
			continue
		} else if !errors.Is(err, plugins.ErrNotFound) {
			return err
		}
		_, err := c.store.CreateInstance(ctx, plugins.CreateInstanceInput{
			ID: s.InstanceID, PluginID: p.ID, PluginVersion: p.Version, Name: s.Name,
			Enabled: true, Deletable: false, Settings: s.Settings, ApprovePermissions: true,
		})
		if err != nil && !errors.Is(err, plugins.ErrConflict) {
			return fmt.Errorf("create default instance %s: %w", s.InstanceID, err)
		}
	}
	return nil
}

// Offers lists the bundled plugins and whether each is installed. Retired
// plugins (see retired_voice.go) are left out: the startup migration replaces
// them, and offering them again would only see them removed at the next start.
func (c *Catalog) Offers(ctx context.Context) ([]Offer, error) {
	retired := map[string]bool{}
	for _, id := range RetiredVoicePluginIDs() {
		retired[id] = true
	}
	out := make([]Offer, 0, len(c.entries))
	for i, e := range c.entries {
		m := c.metas[i]
		if retired[m.ID] {
			continue
		}
		_, err := c.store.Latest(ctx, m.ID)
		if err != nil && !errors.Is(err, plugins.ErrNotFound) {
			return nil, err
		}
		out = append(out, Offer{ID: m.ID, Name: m.Name, Version: m.Version, Adapter: m.Adapter,
			Purpose: m.Purpose, Protected: e.Protected, Installed: err == nil,
			Author: m.Author, AuthorURL: m.AuthorURL, Published: m.Published, Licence: m.Licence})
	}
	return out, nil
}

// Install installs a bundled plugin by id. Installing one that is already
// installed brings it up to date. A retired plugin is refused: its replacement
// is installed by the startup migration instead.
func (c *Catalog) Install(ctx context.Context, id string) error {
	for _, rid := range RetiredVoicePluginIDs() {
		if id == rid {
			return plugins.ErrNotFound
		}
	}
	for i, m := range c.metas {
		if m.ID == id {
			return c.install(ctx, i)
		}
	}
	return plugins.ErrNotFound
}

// RecommendedTools returns the tools a default instance suggests for
// one-click approval, or nil for any other instance.
func (c *Catalog) RecommendedTools(instanceID string) []string {
	for _, e := range c.entries {
		for _, s := range e.Seeds {
			if s.InstanceID == instanceID {
				return s.RecommendedTools
			}
		}
	}
	return nil
}

// VoiceModule returns the browser module of a bundled voice plugin by plugin
// id and engine id ("" for a flat plugin). The caller checks it against the
// plugin's pinned hash.
func (c *Catalog) VoiceModule(pluginID, engineID string) ([]byte, bool) {
	for i, e := range c.entries {
		if c.metas[i].ID != pluginID {
			continue
		}
		if engineID == "" {
			if len(e.Module) > 0 {
				return e.Module, true
			}
			return nil, false
		}
		b, ok := e.EngineModules[engineID]
		return b, ok && len(b) > 0
	}
	return nil, false
}

// BundledVersion returns the version of the bundled copy of a plugin id. It
// lets callers tell whether the installed version is the one that ships in the
// binary (its browser modules come from the catalog) or a different one, such
// as a registry upgrade (its modules are stored with the plugin files).
func (c *Catalog) BundledVersion(pluginID string) (string, bool) {
	for _, m := range c.metas {
		if m.ID == pluginID {
			return m.Version, true
		}
	}
	return "", false
}
