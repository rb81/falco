// This file serves the web-reading API. A reading instance is one account of
// any reading plugin: the adapter fetches only addresses the owner approved
// for that instance (grants), and pending address requests are decided here.
// Settings follow the plugin's declared schema, so this file knows no plugin.
package web

import (
	"errors"
	"net/http"
	"strconv"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/reading"
)

// readingRoutes registers the web-reading endpoints.
func (s *Server) readingRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/reading", s.getReading)
	m.HandleFunc("POST /api/reading", s.createReading)
	m.HandleFunc("PUT /api/reading/{id}", s.updateReading)
	m.HandleFunc("DELETE /api/reading/{id}", s.deleteReading)
	m.HandleFunc("DELETE /api/reading/{id}/grants", s.revokeReadingGrant)
	m.HandleFunc("GET /api/reading-requests", s.getReadingRequests)
	m.HandleFunc("POST /api/reading-requests/{id}/decide", s.decideReadingRequest)
}

// readingView is one reading account with its approved addresses.
type readingView struct {
	instanceView
	Access string          `json:"access"`
	Grants []reading.Grant `json:"grants"`
}

// readingIn is the body of reading create and update requests.
type readingIn struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	PluginID      string         `json:"plugin_id"`
	Settings      map[string]any `json:"settings"`
	ClearSecrets  []string       `json:"clear_secrets"`
	Access        string         `json:"access"`
	Approve       bool           `json:"approve"`
	AllowInsecure *bool          `json:"allow_insecure_http"`
	AllowPrivate  *bool          `json:"allow_private_network"`
	Enabled       *bool          `json:"enabled"`
}

// accessLevelsOf lists one adapter's access levels, least access first.
func accessLevelsOf(adapter string) []accessView {
	out := []accessView{}
	for _, l := range pluginmeta.AccessLevels(adapter) {
		out = append(out, accessView{Name: l.Name, Label: l.Label, Description: l.Description})
	}
	return out
}

// loadReading builds one account view with its grants.
func (s *Server) loadReading(r *http.Request, in plugins.Instance) (readingView, error) {
	grants, err := s.d.Reading.ListGrants(r.Context(), in.ID)
	if err != nil {
		return readingView{}, err
	}
	if grants == nil {
		grants = []reading.Grant{}
	}
	return readingView{instanceView: s.viewOf(r.Context(), in), Access: in.Access, Grants: grants}, nil
}

// readingInstance loads a reading instance by path id or writes a 404.
func (s *Server) readingInstance(w http.ResponseWriter, r *http.Request) (plugins.Instance, bool) {
	inst, err := s.instanceOf(r.Context(), r.PathValue("id"), reading.Adapter)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, false
	}
	return inst, true
}

// getReading lists reading accounts, the installed reading plugins with their
// settings schema, and the access levels on offer.
func (s *Server) getReading(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	all, err := s.instancesOfAdapter(r.Context(), reading.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load reading accounts")
		return
	}
	kinds, err := s.pluginViews(r.Context(), reading.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load reading accounts")
		return
	}
	out := []readingView{}
	for _, in := range all {
		v, err := s.loadReading(r, in)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load reading accounts")
			return
		}
		out = append(out, v)
	}
	s.json(w, http.StatusOK, map[string]any{
		"reading": out, "plugins": kinds,
		"access_levels": accessLevelsOf(reading.Adapter), "default_access": pluginmeta.DefaultAccess(reading.Adapter),
	})
}

// createReading adds a reading account. An empty access level means the least
// access (read only).
func (s *Server) createReading(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	var in readingIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval are required")
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(reading.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	p, err := s.pluginFor(r.Context(), reading.Adapter, in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	insecure, private := in.AllowInsecure != nil && *in.AllowInsecure, in.AllowPrivate != nil && *in.AllowPrivate
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: in.Settings, Access: in.Access,
		ApprovePermissions: true, ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), inst.ID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	v, err := s.loadReading(r, got)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load reading account")
		return
	}
	s.json(w, http.StatusCreated, v)
}

// updateReading changes an account's name, settings, access level, network
// opt-ins or enabled switch.
func (s *Server) updateReading(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	var in readingIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.readingInstance(w, r)
	if !ok {
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(reading.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	name, nameOK := cleanText(in.Name, 100)
	if in.Name != "" && !nameOK {
		s.fail(w, http.StatusBadRequest, "the name is not valid text (100 bytes at most)")
		return
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), cur.PluginID, cur.PluginVersion)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	insecure, private := cur.ApprovedHTTPInsecure, cur.ApprovedPrivateNet
	if in.AllowInsecure != nil {
		insecure = *in.AllowInsecure
	}
	if in.AllowPrivate != nil {
		private = *in.AllowPrivate
	}
	secretNames := map[string]bool{}
	for _, st := range p.Meta.Settings {
		if st.Type == "secret" {
			secretNames[st.Name] = true
		}
	}
	settings := map[string]any{}
	for k, v := range cur.Settings {
		settings[k] = v
	}
	for k, v := range in.Settings {
		if secretNames[k] && v == "" {
			continue
		}
		// An emptied optional field removes the stored value.
		if s, isText := v.(string); isText && s == "" && !secretNames[k] {
			delete(settings, k)
			continue
		}
		settings[k] = v
	}
	if _, err := s.d.Plugins.UpdateSettings(r.Context(), cur.ID, settings, in.ClearSecrets, &insecure, &private); err != nil {
		s.pluginErr(w, err)
		return
	}
	if in.Name != "" && name != cur.Name {
		if err := s.d.Plugins.SetName(r.Context(), cur.ID, name); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	if in.Access != "" && in.Access != cur.Access {
		if err := s.d.Plugins.SetAccess(r.Context(), cur.ID, in.Access); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	if in.Enabled != nil {
		if err := s.d.Plugins.SetEnabled(r.Context(), cur.ID, *in.Enabled); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), cur.ID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	v, err := s.loadReading(r, got)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load reading account")
		return
	}
	s.json(w, http.StatusOK, v)
}

// deleteReading removes an account; its grants, requests and stored pages go
// with it (the tables reference the instance ON DELETE CASCADE).
func (s *Server) deleteReading(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	cur, ok := s.readingInstance(w, r)
	if !ok {
		return
	}
	if err := s.d.Plugins.DeleteInstance(r.Context(), cur.ID); err != nil {
		s.pluginErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revokeReadingGrant removes one approved address or site from an account.
// The body names the grant exactly as the list returned it.
func (s *Server) revokeReadingGrant(w http.ResponseWriter, r *http.Request) {
	if s.d.Reading == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	cur, ok := s.readingInstance(w, r)
	if !ok {
		return
	}
	var g reading.Grant
	if !s.readJSON(w, r, &g) {
		return
	}
	if err := s.d.Reading.RevokeGrant(r.Context(), cur.ID, g); err != nil {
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
