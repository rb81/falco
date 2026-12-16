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

// VoiceModule returns the module for a plugin id, or false if it has none.
func (m moduleSource) VoiceModule(id string) ([]byte, bool) {
	if b, ok := m.official.VoiceModule(id); ok {
		return b, true
	}
	b, found, err := m.store.File(context.Background(), id, "module.js")
	return b, found && err == nil
}
