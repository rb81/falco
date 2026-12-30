// This file defines one downloadable model of a voice plugin — the flat
// single-engine declaration or one engine of a multi-engine plugin — and
// resolves which engine a plugin's operations use. Everything that fetched,
// stored or served model files used to key on the plugin alone; with several
// engines per plugin they key on the plugin and the engine.
package voice

import (
	"context"
	"errors"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// Model is the downloadable declaration of one engine of a voice plugin: the
// flat single-engine plugin (Engine "") or one entry of a multi-engine
// plugin's engines list.
type Model struct {
	// Engine is the engine id, or "" for a flat single-engine plugin.
	Engine string
	// Version is the model and glue version; the cache directory uses it.
	Version string
	// Module pins the browser module of this engine.
	Module pluginmeta.VoiceFile
	// Requirements describe what the device needs for this model.
	Requirements pluginmeta.VoiceRequirements
	// Sources list where the model files can be downloaded from.
	Sources []pluginmeta.VoiceSource
	// Voices are this model's selectable voices (tts only).
	Voices []pluginmeta.VoiceChoice
	// Prepare says this model wants the plugin's prepare operation.
	Prepare bool
	// AccountVoices (flat remote plugins only) accepts any well-shaped voice
	// id besides the listed ones.
	AccountVoices bool
}

// Models returns the downloadable models of a voice declaration: one flat
// model, or one per engine.
func Models(v *pluginmeta.Voice) []Model {
	if v == nil {
		return nil
	}
	if len(v.Engines) == 0 {
		return []Model{{
			Version: v.Version, Module: v.Module, Requirements: v.Requirements,
			Sources: v.Sources, Voices: v.Voices, Prepare: v.Prepare,
			AccountVoices: v.AccountVoices,
		}}
	}
	out := make([]Model, 0, len(v.Engines))
	for _, e := range v.Engines {
		out = append(out, Model{
			Engine: e.ID, Version: e.Version, Module: e.Module,
			Requirements: e.Requirements, Sources: e.Sources, Voices: e.Voices,
			Prepare: e.Prepare,
		})
	}
	return out
}

// ModelFor returns the model of one engine. An empty engineID returns the
// first model, which is the flat model of a flat plugin; operation paths
// resolve the engine with SelectedEngine first, so the first model is never
// picked silently there. The bool is false when the engine id is unknown.
func ModelFor(v *pluginmeta.Voice, engineID string) (Model, bool) {
	models := Models(v)
	if len(models) == 0 {
		return Model{}, false
	}
	if engineID == "" {
		return models[0], true
	}
	for _, m := range models {
		if m.Engine == engineID {
			return m, true
		}
	}
	return Model{}, false
}

// Allows reports whether id may be used as this model's voice: one it lists,
// or, for a flat remote plugin with account voices, any id of a valid shape.
func (m Model) Allows(id string) bool {
	for _, c := range m.Voices {
		if c.ID == id {
			return true
		}
	}
	return m.AccountVoices && pluginmeta.ValidVoiceID(id)
}

// key is the queue and status key of one model: the plugin id alone for a
// flat plugin, plugin and engine for a multi-engine one.
func (m Model) key(pluginID string) string {
	if m.Engine == "" {
		return pluginID
	}
	return pluginID + "/" + m.Engine
}

// ErrNotConfigured means a multi-engine voice plugin has no engine chosen:
// no enabled instance carries a valid engine setting. Voice work refuses
// rather than silently running on the first listed engine, so nothing runs
// on an engine the user did not pick.
var ErrNotConfigured = errors.New("voice: pick an engine in Settings first")

// SelectedEngine returns the engine id a plugin's operations use: "" for a
// flat plugin, or — for a multi-engine plugin — the engine named in the first
// enabled instance's setting (the rule prepare already uses). When no enabled
// instance has a valid setting, it returns ErrNotConfigured instead of
// falling back to the first listed engine.
func (c *Client) SelectedEngine(ctx context.Context, p plugins.Plugin) (string, error) {
	v := p.Meta.Voice
	if v == nil || len(v.Engines) == 0 {
		return "", nil
	}
	instances, err := c.plugins.InstancesOf(ctx, p.ID)
	if err != nil {
		return "", err
	}
	for _, in := range instances {
		if !in.Enabled {
			continue
		}
		if id, ok := in.Settings[v.EngineSetting].(string); ok && v.Engine(id) != nil {
			return id, nil
		}
		break
	}
	return "", ErrNotConfigured
}
