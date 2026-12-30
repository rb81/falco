// This file serves the plugin store API: the opt-in state, terms acceptance
// and the cached registry listing. The store is off by default, enabling
// requires accepting the current terms, and every endpoint answers 501 when
// the app wired no store. Downloading and installing packages is a separate
// flow (see plugin_upload.go); this file only shows what the registry offers.
package web

import (
	"context"
	"errors"
	"net/http"

	"falco/internal/plugins"
	"falco/internal/pluginstore"
)

// StoreListing fetches the registry listing, downloads packages and checks
// for updates; *pluginstore.Client implements it, and tests substitute a fake
// so no handler test touches the network.
type StoreListing interface {
	Index(ctx context.Context, store *pluginstore.Store, force bool) (*pluginstore.Index, error)
	DownloadPackage(ctx context.Context, store *pluginstore.Store, pluginID string, entry pluginstore.IndexVersion) ([]byte, error)
	CheckUpdates(ctx context.Context, store *pluginstore.Store, ps *plugins.Store, load func(ctx context.Context, code string) error, loadModule func(ctx context.Context, code, kind string) error) ([]pluginstore.UpdateResult, error)
}

// storeRoutes registers the plugin store endpoints.
func (s *Server) storeRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/store", s.getStore)
	m.HandleFunc("POST /api/store/enable", s.enableStore)
	m.HandleFunc("POST /api/store/disable", s.disableStore)
	m.HandleFunc("POST /api/store/refresh", s.refreshStore)
	m.HandleFunc("POST /api/store/download", s.downloadStorePackage)
	m.HandleFunc("POST /api/store/install/{token}", s.installStorePackage)
	m.HandleFunc("DELETE /api/store/download/{token}", s.rejectStorePackage)
}

// storeState is the GET /api/store answer: the opt-in state, the terms the
// enable dialog shows, and — only while the store is active — the listing.
type storeState struct {
	Active              bool                      `json:"active"`
	Enabled             bool                      `json:"enabled"`
	TermsAccepted       bool                      `json:"terms_accepted"`
	TermsVersion        string                    `json:"terms_version"`
	CurrentTermsVersion string                    `json:"current_terms_version"`
	TermsText           string                    `json:"terms_text"`
	Plugins             []pluginstore.IndexPlugin `json:"plugins,omitempty"`
	ListingError        string                    `json:"listing_error,omitempty"`
}

// storeUnavailable answers 501 when the app wired no store client.
func (s *Server) storeUnavailable(w http.ResponseWriter) bool {
	if s.d.Store != nil && s.d.StoreClient != nil {
		return false
	}
	s.fail(w, http.StatusNotImplemented, "the plugin store is not available in this build")
	return true
}

// readStoreState collects the opt-in state and, while active, the listing.
func (s *Server) readStoreState(ctx context.Context) (storeState, error) {
	st := storeState{
		CurrentTermsVersion: pluginstore.CurrentTermsVersion,
		TermsText:           pluginstore.TermsText,
	}
	var err error
	if st.Enabled, err = s.d.Store.Enabled(ctx); err != nil {
		return st, err
	}
	if st.TermsVersion, err = s.d.Store.TermsVersion(ctx); err != nil {
		return st, err
	}
	st.TermsAccepted = st.TermsVersion == pluginstore.CurrentTermsVersion
	if st.Active, err = s.d.Store.Active(ctx); err != nil {
		return st, err
	}
	if st.Active {
		idx, err := s.d.StoreClient.Index(ctx, s.d.Store, false)
		if err != nil {
			st.ListingError = "The registry listing could not be loaded."
		} else {
			st.Plugins = idx.Plugins
		}
	}
	return st, nil
}

// getStore answers the store state and, while active, the cached listing.
func (s *Server) getStore(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	st, err := s.readStoreState(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the store state")
		return
	}
	s.json(w, http.StatusOK, st)
}

// enableStore accepts the terms version the dialog showed and turns the store
// on, then answers with the fresh state. A stale terms version is refused so
// the user always accepts the text they actually read.
func (s *Server) enableStore(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	var in struct {
		TermsVersion string `json:"terms_version"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	if err := s.d.Store.AcceptTerms(ctx, in.TermsVersion); err != nil {
		if errors.Is(err, pluginstore.ErrInvalid) {
			s.fail(w, http.StatusBadRequest, "those terms are not current; reload the page and try again")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not record the terms acceptance")
		return
	}
	if err := s.d.Store.SetEnabled(ctx, true); err != nil {
		if errors.Is(err, pluginstore.ErrTermsRequired) {
			s.fail(w, http.StatusConflict, "accept the current terms first")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not turn the store on")
		return
	}
	s.getStore(w, r)
}

// disableStore turns the store off and answers with the fresh state. The
// accepted terms and the cached listing are kept.
func (s *Server) disableStore(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	if err := s.d.Store.SetEnabled(r.Context(), false); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not turn the store off")
		return
	}
	s.getStore(w, r)
}

// refreshStore refetches the listing, ignoring the cache freshness window.
// It requires an active store and answers with the fresh state.
func (s *Server) refreshStore(w http.ResponseWriter, r *http.Request) {
	if s.storeUnavailable(w) {
		return
	}
	active, err := s.d.Store.Active(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the store state")
		return
	}
	if !active {
		s.fail(w, http.StatusConflict, "turn the store on first")
		return
	}
	if _, err := s.d.StoreClient.Index(r.Context(), s.d.Store, true); err != nil {
		s.fail(w, http.StatusBadGateway, "the registry listing could not be loaded")
		return
	}
	// Install newer listed versions after review; instances that need more
	// permission wait for the Update review. Failures do not fail the refresh.
	if s.d.Plugins != nil {
		_, _ = s.d.StoreClient.CheckUpdates(r.Context(), s.d.Store, s.d.Plugins, s.d.PluginCheck, s.d.PluginModuleCheck)
	}
	s.getStore(w, r)
}
