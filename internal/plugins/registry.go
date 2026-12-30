// This file lets the store hold plugins downloaded from the official plugin
// registry after the user reviewed and approved them. Registry plugins are
// official like bundled ones, so they can upgrade a bundled install of the
// same id and can never replace a plugin the user added; the origin checks in
// checkOrigin enforce that. The download itself is verified against the
// registry listing before this code runs; see the pluginstore package.
package plugins

import (
	"context"
	"fmt"
	"strings"

	"falco/internal/pluginmeta"
)

// InstallRegistry stores a plugin downloaded from the official registry and
// approved in review. Moving an installed plugin backwards is refused by
// checkOrigin inside the store lock, so two concurrent installs cannot both
// pass the check; the same-version and origin rules are enforced by install
// like for every source.
func (s *Store) InstallRegistry(ctx context.Context, in ThirdPartyInput) (Plugin, error) {
	if _, err := pluginmeta.Parse(strings.NewReader(in.Source)); err != nil {
		return Plugin{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := validatePluginFiles(in.Files); err != nil {
		return Plugin{}, err
	}
	return s.install(ctx, in.Source, OriginRegistry, in.Files)
}
