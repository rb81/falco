// This file gives the voice service one place to ask for a browser voice
// module: the plugins that ship with Falco first, then ones the user added.
package app

import (
	"context"

	"falco/internal/bundled"
	"falco/internal/plugins"
)

// moduleSource finds a voice plugin's browser module. The voice service
// checks the bytes against the hash the plugin pinned, so a stored file that
// was changed is refused there.
type moduleSource struct {
	official *bundled.Catalog
	store    *plugins.Store
}

// VoiceModule returns the module for a plugin id and engine id ("" for a flat
// plugin), or false if it has none. Bundled plugins come first; a plugin the
// user added keeps its module in the stored package files, named module.js for
// a flat plugin and module-<engine>.js for one engine of a multi-engine plugin.
func (m moduleSource) VoiceModule(id, engineID string) ([]byte, bool) {
	if b, ok := m.official.VoiceModule(id, engineID); ok {
		return b, true
	}
	name := "module.js"
	if engineID != "" {
		name = "module-" + engineID + ".js"
	}
	b, found, err := m.store.File(context.Background(), id, name)
	return b, found && err == nil
}
