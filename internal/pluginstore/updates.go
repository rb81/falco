// This file checks the registry listing for newer versions of installed
// plugins and installs them after review. It runs at startup and on a store
// refresh, only while the store is active; instances move to a new version
// only when it asks for no new permissions (UpgradeInstances), and the rest
// wait for the owner's Update review like any other upgrade.
package pluginstore

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/pluginmeta"
	"falco/internal/pluginpkg"
	"falco/internal/plugins"
)

// UpdateResult describes one installed plugin the check looked at.
type UpdateResult struct {
	ID      string
	From    string
	To      string
	Skipped string // why the newer version was not installed, empty when it was
}

// CheckUpdates installs newer listed versions of installed plugins after
// review. It does nothing while the store is not active. A blocked review,
// a failed download or a failed install skips that plugin and is reported in
// its result; a listing failure returns the error so the caller can decide
// (startup logs and continues, so being offline never breaks startup). load
// and loadModule vet the plugin's source and its browser voice modules; either
// may be nil, which skips that check.
func (c *Client) CheckUpdates(ctx context.Context, store *Store, ps *plugins.Store, load func(ctx context.Context, code string) error, loadModule func(ctx context.Context, code, kind string) error) ([]UpdateResult, error) {
	active, err := store.Active(ctx)
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, nil
	}
	idx, err := c.Index(ctx, store, false)
	if err != nil {
		return nil, err
	}
	// The review reports installed plugins as not official so upgrades show
	// the update notice; InstallRegistry and checkOrigin enforce the real
	// origin rules at install time.
	env := pluginpkg.Env{
		Lookup: func(ctx context.Context, id string) (pluginpkg.Existing, error) {
			p, err := ps.Latest(ctx, id)
			if errors.Is(err, plugins.ErrNotFound) {
				return pluginpkg.Existing{}, nil
			}
			if err != nil {
				return pluginpkg.Existing{}, err
			}
			return pluginpkg.Existing{Found: true, Version: p.Version, Digest: p.Digest, Records: p.Meta.Records}, nil
		},
		Load:       load,
		LoadModule: loadModule,
	}
	installed, err := ps.ListPlugins(ctx, "")
	if err != nil {
		return nil, err
	}
	var results []UpdateResult
	for _, p := range installed {
		entry := latestEntry(idx, p.ID)
		if entry == nil || pluginmeta.CompareVersions(entry.Version, p.Version) <= 0 {
			continue
		}
		res := UpdateResult{ID: p.ID, From: p.Version, To: entry.Version}
		if err := c.installListed(ctx, store, ps, env, p.ID, *entry); err != nil {
			res.Skipped = err.Error()
		}
		results = append(results, res)
	}
	return results, nil
}

// latestEntry returns the listing entry of a plugin's newest listed version,
// or nil when the plugin is not in the listing.
func latestEntry(idx *Index, id string) *IndexVersion {
	for _, p := range idx.Plugins {
		if p.ID != id {
			continue
		}
		var best *IndexVersion
		for i := range p.Versions {
			v := &p.Versions[i]
			if best == nil || pluginmeta.CompareVersions(v.Version, best.Version) > 0 {
				best = v
			}
		}
		return best
	}
	return nil
}

// installListed downloads, reviews and installs one listed version, then moves
// instances whose approval still applies. Instances that need more permission
// stay on their version and wait for the Update review.
func (c *Client) installListed(ctx context.Context, store *Store, ps *plugins.Store, env pluginpkg.Env, id string, entry IndexVersion) error {
	data, err := c.DownloadPackage(ctx, store, id, entry)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	pkg, err := pluginpkg.Open(data)
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	review, err := pluginpkg.Inspect(ctx, pkg, env)
	if err != nil {
		return fmt.Errorf("review: %w", err)
	}
	if review.Blocked {
		return fmt.Errorf("review blocked the update")
	}
	// A new version whose skill text differs would replace the agent
	// instructions the plugin seeds at install time, before any instance move
	// is reviewed, so it waits for the owner's own download and review.
	cur, err := ps.Latest(ctx, id)
	if err != nil && !errors.Is(err, plugins.ErrNotFound) {
		return fmt.Errorf("read the installed plugin: %w", err)
	}
	if err == nil && cur.Meta.Skill != pkg.Meta.Skill {
		return fmt.Errorf("the new version changes the plugin's skill text, so it waits for your review")
	}
	in := plugins.ThirdPartyInput{Source: pkg.Source, Files: pkg.InstallFiles()}
	if _, err := ps.InstallRegistry(ctx, in); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	// Instances that ask for nothing new move on their own; the rest wait.
	_ = ps.UpgradeInstances(ctx, id, entry.Version)
	return nil
}
