// This file serves the calendar API. A calendar instance is one account of
// any calendar plugin: its settings follow the plugin's declared schema, so
// this file knows no provider. The instance also has an access level chosen
// by the user. The level decides which tools workers get, and choosing it is
// the approval: the tools are defined by the calendar adapter, not by the
// server, so there is no per-tool review. Secret settings are write-only:
// they can be set and cleared but are never returned.
package web

import (
	"errors"
	"net/http"

	"falco/internal/calendar"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// calendarRoutes registers the calendar endpoints.
func (s *Server) calendarRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/calendars", s.getCalendars)
	m.HandleFunc("POST /api/calendars", s.createCalendar)
	m.HandleFunc("PUT /api/calendars/{id}", s.updateCalendar)
	m.HandleFunc("DELETE /api/calendars/{id}", s.deleteCalendar)
	m.HandleFunc("POST /api/calendars/{id}/test", s.testCalendar)
}

// accessView describes one access level for the browser.
type accessView struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// calendarView is one calendar account with its level, health and tools.
type calendarView struct {
	instanceView
	Access string    `json:"access"`
	Health mcpHealth `json:"health"`
	// Tools are the names of the tools workers currently get from this account.
	Tools []string `json:"tools"`
	// OwnerUploadAvailable is present only for files accounts.
	OwnerUploadAvailable *bool `json:"owner_upload_available,omitempty"`
}

// accessLevels lists the calendar access levels, least access first.
func accessLevels() []accessView {
	out := []accessView{}
	for _, l := range pluginmeta.AccessLevels(calendar.Adapter) {
		out = append(out, accessView{Name: l.Name, Label: l.Label, Description: l.Description})
	}
	return out
}

// loadCalendar builds the view of one calendar instance.
func (s *Server) loadCalendar(r *http.Request, in plugins.Instance) (calendarView, error) {
	list, err := s.d.Policy.List(r.Context(), in.ID)
	if err != nil {
		return calendarView{}, err
	}
	tools := []string{}
	for _, st := range list {
		if st.Approved {
			tools = append(tools, st.Tool.Name)
		}
	}
	return calendarView{instanceView: s.viewOf(r.Context(), in), Access: in.Access, Health: s.healthOf(in), Tools: tools}, nil
}

// calendarInstance loads a calendar instance by path id or writes a 404.
func (s *Server) calendarInstance(w http.ResponseWriter, r *http.Request) (plugins.Instance, bool) {
	inst, err := s.instanceOf(r.Context(), r.PathValue("id"), calendar.Adapter)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, false
	}
	return inst, true
}

// getCalendars lists calendar accounts, the installed calendar plugins with
// their settings schema, and the access levels on offer.
func (s *Server) getCalendars(w http.ResponseWriter, r *http.Request) {
	all, err := s.instancesOfAdapter(r.Context(), calendar.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load calendars")
		return
	}
	kinds, err := s.pluginViews(r.Context(), calendar.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load calendars")
		return
	}
	out := []calendarView{}
	for _, in := range all {
		v, err := s.loadCalendar(r, in)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load calendars")
			return
		}
		out = append(out, v)
	}
	s.json(w, http.StatusOK, map[string]any{
		"calendars": out, "plugins": kinds, "access_levels": accessLevels(), "default_access": pluginmeta.DefaultAccess(calendar.Adapter),
	})
}

// calendarIn is the body of calendar create and update requests. Settings are
// keyed by the plugin's declared setting names. On update only the keys sent
// change; an empty secret value keeps the stored secret.
type calendarIn struct {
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

// createCalendar adds a calendar account. An empty access level means the
// least access (read only). Tools appear as soon as the account is saved.
func (s *Server) createCalendar(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval of the destination are required")
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(calendar.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	p, err := s.pluginFor(r.Context(), calendar.Adapter, in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	insecure, private := in.AllowInsecure != nil && *in.AllowInsecure, in.AllowPrivate != nil && *in.AllowPrivate
	if msg, ok := checkDestinations(p.Meta, in.Settings, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: in.Settings, Access: in.Access,
		ApprovePermissions: true, ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if err := s.d.Calendar.Sync(r.Context(), inst.ID); err != nil {
		s.fail(w, http.StatusInternalServerError, "account saved but its tools could not be set up")
		return
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), inst.ID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	v, _ := s.loadCalendar(r, got)
	s.json(w, http.StatusCreated, v)
}

// updateCalendar changes an account's name, settings, access level or toggle.
// A new access level takes effect at once: tools the level no longer allows
// are removed and refused immediately.
func (s *Server) updateCalendar(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.calendarInstance(w, r)
	if !ok {
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(calendar.Adapter, in.Access) {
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
	if msg, ok := checkDestinations(p.Meta, settings, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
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
		if err := s.d.Calendar.Sync(r.Context(), cur.ID); err != nil {
			s.fail(w, http.StatusInternalServerError, "access saved but tools could not be updated")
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
	v, err := s.loadCalendar(r, got)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load calendar")
		return
	}
	s.json(w, http.StatusOK, v)
}

// deleteCalendar removes an account, its tools and its stored password.
func (s *Server) deleteCalendar(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.calendarInstance(w, r)
	if !ok {
		return
	}
	if _, err := s.d.Policy.RevokeServer(r.Context(), cur.ID); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not revoke tools")
		return
	}
	if err := s.d.Plugins.DeleteInstance(r.Context(), cur.ID); err != nil {
		s.pluginErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testCalendar checks the connection by listing the account's calendars. It
// works at every access level and remembers the result for the status light.
func (s *Server) testCalendar(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.calendarInstance(w, r)
	if !ok {
		return
	}
	if !cur.Enabled {
		s.fail(w, http.StatusConflict, "the calendar is switched off")
		return
	}
	out, err := s.d.Calendar.Run(r.Context(), cur, calendar.OpListCalendars, []byte(`{}`))
	if err != nil {
		msg := "the server could not be reached or gave an invalid reply"
		switch {
		case errors.Is(err, calendar.ErrAuth):
			msg = "the server rejected the login details"
		case errors.Is(err, calendar.ErrUnsupported):
			msg = "no calendars were found with these settings; check the address"
		case errors.Is(err, calendar.ErrRateLimited):
			msg = "the server is rate limiting requests; try again later"
		}
		s.setHealth(cur.ID, "error", msg)
		s.fail(w, http.StatusBadGateway, msg)
		return
	}
	s.setHealth(cur.ID, "ok", "")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s.redact(out)))
}
