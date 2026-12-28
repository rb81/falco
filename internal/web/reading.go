// This file serves the web-reading API. The bundled scraper is a feature
// plugin: it is installed once, has no accounts, and the core keeps one
// hidden instance for it. This file therefore exposes the plugin itself —
// its on/off switch and its approved addresses — never an account list.
// Pending address requests are decided here and on the Review page.
package web

import (
	"errors"
	"net/http"
	"strconv"

	"falco/internal/plugins"
	"falco/internal/reading"
)

// readingRoutes registers the web-reading endpoints.
func (s *Server) readingRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/reading", s.getReading)
	m.HandleFunc("PUT /api/reading", s.setReadingEnabled)
	m.HandleFunc("DELETE /api/reading/grants", s.revokeReadingGrant)
	m.HandleFunc("GET /api/reading-requests", s.getReadingRequests)
	m.HandleFunc("POST /api/reading-requests/{id}/decide", s.decideReadingRequest)
}

// readingState is what the Web reading page shows: the plugin and its
// approved addresses.
type readingState struct {
	Plugin readingPlugin   `json:"plugin"`
	Grants []reading.Grant `json:"grants"`
}

// readingPlugin is the feature plugin's public state.
type readingPlugin struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Enabled bool   `json:"enabled"`
}

// readingFeature loads the one hidden instance and its plugin for the
// settings page, or writes a 404 when no reading plugin is installed. It uses
// the settings lookup, which ignores enabled state, so a disabled scraper can
// be shown and switched back on.
func (s *Server) readingFeature(w http.ResponseWriter, r *http.Request) (plugins.Instance, plugins.Plugin, bool) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, plugins.Plugin{}, false
	}
	inst, err := s.d.Reading.SettingsInstance(r.Context())
	if err != nil {
		s.fail(w, http.StatusNotFound, "no reading plugin is installed")
		return plugins.Instance{}, plugins.Plugin{}, false
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), inst.PluginID, inst.PluginVersion)
	if err != nil {
		s.fail(w, http.StatusNotFound, "no reading plugin is installed")
		return plugins.Instance{}, plugins.Plugin{}, false
	}
	return inst, p, true
}

// getReading returns the feature plugin's state and its approved addresses.
func (s *Server) getReading(w http.ResponseWriter, r *http.Request) {
	inst, p, ok := s.readingFeature(w, r)
	if !ok {
		return
	}
	enabled, err := s.d.Plugins.PluginEnabled(r.Context(), p.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load web reading")
		return
	}
	grants, err := s.d.Reading.ListGrants(r.Context(), inst.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load web reading")
		return
	}
	if grants == nil {
		grants = []reading.Grant{}
	}
	s.json(w, http.StatusOK, readingState{
		Plugin: readingPlugin{ID: p.ID, Name: p.Meta.Name, Version: p.Version, Enabled: enabled && inst.Enabled},
		Grants: grants,
	})
}

// setReadingEnabled switches the whole feature plugin on or off.
func (s *Server) setReadingEnabled(w http.ResponseWriter, r *http.Request) {
	inst, p, ok := s.readingFeature(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Plugins.SetPluginEnabled(r.Context(), p.ID, in.Enabled); err != nil {
		s.pluginErr(w, err)
		return
	}
	enabled, err := s.d.Plugins.PluginEnabled(r.Context(), p.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load web reading")
		return
	}
	s.json(w, http.StatusOK, readingPlugin{ID: p.ID, Name: p.Meta.Name, Version: p.Version, Enabled: enabled && inst.Enabled})
}

// revokeReadingGrant removes one approved address or site from the scraper.
// The body names the grant exactly as the list returned it.
func (s *Server) revokeReadingGrant(w http.ResponseWriter, r *http.Request) {
	inst, _, ok := s.readingFeature(w, r)
	if !ok {
		return
	}
	var g reading.Grant
	if !s.readJSON(w, r, &g) {
		return
	}
	if err := s.d.Reading.RevokeGrant(r.Context(), inst.ID, g); err != nil {
		if errors.Is(err, reading.ErrNotFound) {
			s.fail(w, http.StatusNotFound, "no such grant")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not revoke the grant")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getReadingRequests lists the addresses waiting for the owner's decision.
func (s *Server) getReadingRequests(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	list, err := s.d.Reading.PendingRequests(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load reading requests")
		return
	}
	if list == nil {
		list = []reading.Request{}
	}
	s.json(w, http.StatusOK, map[string]any{"requests": list})
}

// decideReadingRequest settles one pending address request: approving writes
// the grant (scope "page" for the exact address, "host" for the whole site),
// rejecting writes neither; either way an immutable receipt is kept.
func (s *Server) decideReadingRequest(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.fail(w, http.StatusBadRequest, "bad request id")
		return
	}
	var in struct {
		Decision string `json:"decision"`
		Scope    string `json:"scope"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	decided, err := s.d.Reading.DecideRequest(r.Context(), id, in.Decision, in.Scope)
	if err != nil {
		switch {
		case errors.Is(err, reading.ErrNotFound):
			s.fail(w, http.StatusNotFound, "no such request")
		case errors.Is(err, reading.ErrConflict):
			s.fail(w, http.StatusConflict, "the request was already decided")
		case errors.Is(err, reading.ErrInvalidArguments):
			s.fail(w, http.StatusBadRequest, err.Error())
		default:
			s.fail(w, http.StatusInternalServerError, "could not decide the request")
		}
		return
	}
	s.json(w, http.StatusOK, decided)
}
