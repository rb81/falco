// This file names a model source's mirror address (override) in the saved
// preferences. A mirror used to be remembered by its source id alone, but
// source ids repeat across plugins and across the engines of one plugin, so
// one mirror could redirect several models' downloads. Keys are now the full
// name of the source: the plugin id, the engine id when the model is one
// engine of a multi-engine plugin, and the source id, joined with "/". Ids
// never contain "/", so every key is unambiguous. Legacy keys (a bare source
// id) are rewritten on read when they name exactly one source and dropped
// when they are ambiguous or unknown — they were already being applied to
// the wrong models.
package voice

import (
	"strings"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// OverrideKey returns the preferences key of one source of one model.
func OverrideKey(pluginID string, m Model, sourceID string) string {
	if m.Engine != "" {
		return pluginID + "/" + m.Engine + "/" + sourceID
	}
	return pluginID + "/" + sourceID
}

// validOverrideKey reports whether key has the shape of a full override key:
// two segments (plugin, source) or three (plugin, engine, source), each a
// plain identifier.
func validOverrideKey(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if !idPattern.MatchString(p) {
			return false
		}
	}
	return true
}

// resolveOverride finds the model and source a full override key names among
// the installed plugins.
func resolveOverride(list []plugins.Plugin, key string) (pluginID string, m Model, src pluginmeta.VoiceSource, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return "", Model{}, pluginmeta.VoiceSource{}, false
	}
	for _, p := range list {
		if p.ID != parts[0] || p.Meta.Voice == nil {
			continue
		}
		engineID := ""
		if len(parts) == 3 {
			engineID = parts[1]
		}
		m, ok = ModelFor(p.Meta.Voice, engineID)
		if !ok || m.Engine != engineID {
			return "", Model{}, pluginmeta.VoiceSource{}, false
		}
		for _, s := range m.Sources {
			if s.ID == parts[len(parts)-1] {
				return p.ID, m, s, true
			}
		}
		return "", Model{}, pluginmeta.VoiceSource{}, false
	}
	return "", Model{}, pluginmeta.VoiceSource{}, false
}

// NormalizeOverrides rewrites legacy override keys (a bare source id) to
// their full names and drops the ones that name no source or several. Full
// keys pass through unchanged, including ones whose plugin is not installed,
// so a mirror survives a plugin being reinstalled.
func NormalizeOverrides(list []plugins.Plugin, overrides map[string]string) map[string]string {
	out := make(map[string]string, len(overrides))
	for key, base := range overrides {
		if strings.Contains(key, "/") {
			out[key] = base
			continue
		}
		var found pluginIDAndModel
		n := 0
		for _, p := range list {
			if p.Meta.Voice == nil {
				continue
			}
			for _, m := range Models(p.Meta.Voice) {
				for _, s := range m.Sources {
					if s.ID == key {
						n++
						found = pluginIDAndModel{p.ID, m}
					}
				}
			}
		}
		if n == 1 {
			out[OverrideKey(found.pluginID, found.m, key)] = base
		}
	}
	return out
}

// pluginIDAndModel is one model of one installed plugin.
type pluginIDAndModel struct {
	pluginID string
	m        Model
}
