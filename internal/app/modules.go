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
// plugin), or false if it has none. The modules of the bundled version ship in
// the binary; a different installed version, such as a registry upgrade, keeps
// its modules in the stored package files, named module.js for a flat plugin
// and module-<engine>.js for one engine of a multi-engine plugin. The voice
// service checks the bytes against the hash the installed version pinned, so a
// stored file that was changed is refused there.
func (m moduleSource) VoiceModule(id, engineID string) ([]byte, bool) {
	ctx := context.Background()
	p, err := m.store.Latest(ctx, id)
	if err == nil {
		if v, ok := m.official.BundledVersion(id); ok && v == p.Version {
			return m.official.VoiceModule(id, engineID)
		}
		name := "module.js"
		if engineID != "" {
			name = "module-" + engineID + ".js"
		}
		b, found, err := m.store.FileOf(ctx, id, p.Version, name)
		return b, found && err == nil
	}
	return m.official.VoiceModule(id, engineID)
}
