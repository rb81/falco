// This file lets the store hold plugins downloaded from the official plugin
// registry after the user reviewed and approved them. Registry plugins are
// official like bundled ones, so they can upgrade a bundled install of the
// same id and can never replace a plugin the user added; the origin checks in
// checkOrigin enforce that. The download itself is verified against the
// registry listing before this code runs; see the pluginstore package.
package plugins

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"falco/internal/pluginmeta"
)

// InstallRegistry stores a plugin downloaded from the official registry and
// approved in review. It refuses to move an installed plugin backwards; the
// same-version and origin rules are enforced by install like for every source.
func (s *Store) InstallRegistry(ctx context.Context, in ThirdPartyInput) (Plugin, error) {
	meta, err := pluginmeta.Parse(strings.NewReader(in.Source))
	if err != nil {
		return Plugin{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	latest, err := s.Latest(ctx, meta.ID)
	if err == nil && pluginmeta.CompareVersions(meta.Version, latest.Version) < 0 {
		return Plugin{}, fmt.Errorf("%w: version %s is older than the installed version %s", ErrConflict, meta.Version, latest.Version)
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Plugin{}, err
	}
	if err := validatePluginFiles(in.Files); err != nil {
		return Plugin{}, err
	}
	return s.install(ctx, in.Source, OriginRegistry, in.Files)
}
