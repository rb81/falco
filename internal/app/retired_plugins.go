// This file removes bundled plugins that no longer exist so old installs do not keep a plugin with no working backend.
package app

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/plugins"
)

// retiredPlugins lists bundled plugin ids that were removed from Falco.
// "managed-local-files" stored files on this device; the Library replaced it.
// Files it wrote to disk are not deleted.
var retiredPlugins = []string{"managed-local-files"}

// removeRetiredPlugins uninstalls each retired plugin and its accounts. A plugin
// that is not installed is skipped, so running it on every start is safe.
func removeRetiredPlugins(ctx context.Context, store *plugins.Store) error {
	for _, id := range retiredPlugins {
		if err := store.Uninstall(ctx, id); err != nil && !errors.Is(err, plugins.ErrNotFound) {
			return fmt.Errorf("remove retired plugin %s: %w", id, err)
		}
	}
	return nil
}
