// This file serves the store download and install endpoints. Downloading
// takes the same two steps as adding a zip: the package is fetched from the
// registry, verified against the listing entry, reviewed, and held in memory
// under a token; installing re-reviews and then stores it as an official
// plugin. A separate staging area keeps registry downloads apart from zip
// uploads, and the review env reports installed plugins as not official so a
// registry upgrade shows the update notice instead of the third-party block —
// the store's own origin checks still enforce the real rules at install time.
package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"falco/internal/pluginpkg"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
)

// registryReviewEnv is reviewEnv for registry downloads: an installed plugin
// reports as not official, so reviewing a newer registry version of an
// installed official plugin shows the update notice instead of the
// third-party "official id" block. InstallRegistry and checkOrigin still
// enforce the real origin rules when the install happens.
func (s *Server) registryReviewEnv() pluginpkg.Env {
	env := s.reviewEnv()
	base := env.Lookup
	env.Lookup = func(ctx context.Context, id string) (pluginpkg.Existing, error) {
		ex, err := base(ctx, id)
		if err != nil {
			return ex, err
		}
		ex.Official = false
		return ex, nil
	}
	return env
}

// findStoreEntry locates one listed version of a plugin in the index.
func findStoreEntry(idx *pluginstore.Index, id, version string) *pluginstore.IndexVersion {
	for _, p := range idx.Plugins {
		if p.ID != id {
			continue
		}
		for i := range p.Versions {
			if p.Versions[i].Version == version {
				return &p.Versions[i]
			}
		}
	}
	return nil
}

// downloadStorePackage fetches a listed version, verifies it against the
// listing entry, reviews it and holds it under a token. A blocked package is
// answered with its review and no token, like the zip upload.
func (s *Server) downloadStorePackage(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	var in struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	active, err := s.d.Store.Active(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the store state")
		return
	}
	if !active {
		s.fail(w, http.StatusConflict, "turn the store on first")
		return
	}
	idx, err := s.d.StoreClient.Index(ctx, s.d.Store, false)
	if err != nil {
		s.fail(w, http.StatusBadGateway, "the registry listing could not be loaded")
		return
	}
	entry := findStoreEntry(idx, in.ID, in.Version)
	if entry == nil {
		s.fail(w, http.StatusNotFound, "that plugin version is not in the registry listing")
		return
	}
	data, err := s.d.StoreClient.DownloadPackage(ctx, s.d.Store, in.ID, *entry)
	if err != nil {
		if errors.Is(err, pluginstore.ErrIntegrity) {
			s.fail(w, http.StatusBadGateway, "the download did not match the registry listing; nothing was kept")
			return
		}
		s.fail(w, http.StatusBadGateway, "the package could not be downloaded")
		return
	}
	pkg, err := pluginpkg.Open(data)
	if err != nil {
		s.fail(w, http.StatusBadGateway, "the downloaded package is not a valid plugin package")
		return
	}
	review, err := pluginpkg.Inspect(ctx, pkg, s.registryReviewEnv())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not review the plugin")
		return
	}
	out := map[string]any{"review": review, "token": "", "expires_at": ""}
	if !review.Blocked {
		token, exp, err := s.registryStaging.Put(pkg, review)
		if errors.Is(err, pluginpkg.ErrTooMany) {
			s.fail(w, http.StatusTooManyRequests, "too many packages are waiting for review; decide one first")
			return
		}
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not hold the plugin for review")
			return
		}
		out["token"], out["expires_at"] = token, exp.UTC().Format(time.RFC3339)
	}
	s.json(w, http.StatusOK, out)
}

// installStorePackage installs a downloaded package after the user approved
// its review. The review runs again first, because what is installed may have
// changed while the user was reading. The plugin is stored as official, so it
// can upgrade a bundled install of the same id.
func (s *Server) installStorePackage(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	ctx := r.Context()
	// The terms gate fails closed here too: a token issued while the store
	// was active stops being installable when the store is turned off or the
	// terms version moves on, and works again if the store is re-enabled
	// within the token's lifetime.
	active, err := s.d.Store.Active(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the store state")
		return
	}
	if !active {
		s.fail(w, http.StatusConflict, "turn the store on first")
		return
	}
	st, ok := s.registryStaging.Take(r.PathValue("token"))
	if !ok {
		s.fail(w, http.StatusNotFound, "this download has expired; download the plugin again")
		return
	}
	review, err := pluginpkg.Inspect(ctx, st.Package, s.registryReviewEnv())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not review the plugin")
		return
	}
	if review.Blocked {
		s.fail(w, http.StatusConflict, "conflict: the plugin can no longer be installed; download it again to see why")
		return
	}
	in := plugins.ThirdPartyInput{Source: st.Package.Source, Files: st.Package.InstallFiles()}
	p, err := s.d.Plugins.InstallRegistry(ctx, in)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if review.Replaces != "" {
		if err := s.d.Plugins.UpgradeInstances(ctx, p.ID, p.Version); err != nil {
			s.fail(w, http.StatusInternalServerError, "the plugin was installed but its accounts could not be moved to the new version")
			return
		}
	}
	if s.d.Reload != nil {
		s.d.Reload(ctx)
	}
	s.json(w, http.StatusOK, map[string]any{"id": p.ID, "version": p.Version})
}

// rejectStorePackage discards a downloaded package held for review. The
// verified zip stays in the package cache; nothing was installed.
func (s *Server) rejectStorePackage(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	s.registryStaging.Drop(r.PathValue("token"))
	w.WriteHeader(http.StatusNoContent)
}
