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
	"strconv"

	"falco/internal/calendar"
	"falco/internal/channel"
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
	m.HandleFunc("DELETE /api/calendars/{id}/actions/{action}", s.discardCalendarAction)
	m.HandleFunc("GET /api/calendar-invites", s.getCalendarInvites)
	m.HandleFunc("POST /api/calendar-invites/{id}/approve", s.approveCalendarInvite)
	m.HandleFunc("POST /api/calendar-invites/{id}/discard", s.discardCalendarInvite)
}

// invitationsView is the invitation and refresh state of one calendar.
type invitationsView struct {
	calendar.Settings
	// Warning is set when invitations cannot go out: the server does not send
	// them and no mail account is chosen.
	Warning string `json:"warning,omitempty"`
	// Actions are held and recent invitation actions, newest first.
	Actions []calendar.Action `json:"actions"`
}

// mailAccountView is a mail account that can send calendar invitations.
type mailAccountView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

// mailAccounts lists the mail accounts able to send calendar invitations.
func (s *Server) mailAccounts(r *http.Request) []mailAccountView {
	out := []mailAccountView{}
	all, err := s.instancesOfAdapter(r.Context(), channel.Adapter)
	if err != nil {
		return out
	}
	for _, in := range all {
		if snd, err := s.d.Channel.InvitationSender(r.Context(), in.ID); err == nil {
			out = append(out, mailAccountView{ID: in.ID, Name: in.Name, Address: snd.Address})
		}
	}
	return out
}

// invitationsOf builds the invitation state of one calendar.
func (s *Server) invitationsOf(r *http.Request, id string) *invitationsView {
	st, err := s.d.Calendar.Settings(r.Context(), id)
	if err != nil {
		return nil
	}
	// Refresh errors and the organizer address come from the plugin or server,
	// so they get the same known-secret scrub as other shown text.
	st.RefreshError = s.redact(st.RefreshError)
	st.Organizer = s.redact(st.Organizer)
	acts, err := s.d.Calendar.Actions(r.Context(), id, 20)
	if err != nil || acts == nil {
		acts = []calendar.Action{}
	}
	for i := range acts {
		redactCalendarAction(s, &acts[i])
	}
	v := &invitationsView{Settings: st, Actions: acts}
	// Warn only once the server was checked and found not to send.
	if st.InviteEnabled && st.ServerSends == calendar.SendsNo && st.MailInstanceID == "" {
		v.Warning = "This calendar server does not send invitations, so attendees cannot be invited."
		if len(s.mailAccounts(r)) > 0 {
			v.Warning += " Choose an email account below to send them."
		}
	}
	return v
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
	// Invitations holds the invitation switch, sending route and refresh state.
	Invitations *invitationsView `json:"invitations,omitempty"`
}

// accessLevels lists the calendar access levels, least access first.
func accessLevels() []accessView {
	out := []accessView{}
	for _, l := range pluginmeta.AccessLevels(calendar.Adapter) {
		out = append(out, accessView{Name: l.Name, Label: l.Label, Description: l.Description})
	}
	return out
}

// loadCalendar builds the view of one calendar instance, including its
// invitation settings. Other account pages use loadAccount, which leaves them out.
func (s *Server) loadCalendar(r *http.Request, in plugins.Instance) (calendarView, error) {
	v, err := s.loadAccount(r, in)
	if err != nil {
		return v, err
	}
	v.Invitations = s.invitationsOf(r, in.ID)
	return v, nil
}

// loadAccount builds the plain account view shared by the account pages:
// status, access level and approved tools, with no calendar-only data.
func (s *Server) loadAccount(r *http.Request, in plugins.Instance) (calendarView, error) {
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
		"calendars": out, "plugins": kinds, "mail_accounts": s.mailAccounts(r), "access_levels": accessLevels(), "default_access": pluginmeta.DefaultAccess(calendar.Adapter),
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
	// InviteEnabled, MailInstanceID and RefreshSeconds are the adapter's own settings.
	InviteEnabled  *bool   `json:"invite_enabled"`
	MailInstanceID *string `json:"mail_instance_id"`
	RefreshSeconds *int    `json:"refresh_seconds"`
	// ServerMode is "auto", "yes" or "no": what to believe about the server sending invitations.
	ServerMode *string `json:"server_mode"`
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
	if in.InviteEnabled != nil || in.MailInstanceID != nil || in.RefreshSeconds != nil || in.ServerMode != nil {
		_, err := s.d.Calendar.UpdateSettings(r.Context(), cur.ID, calendar.SettingsUpdate{
			InviteEnabled: in.InviteEnabled, MailInstanceID: in.MailInstanceID, RefreshSeconds: in.RefreshSeconds, ServerMode: in.ServerMode})
		if errors.Is(err, calendar.ErrInvalidArguments) {
			s.fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not save the invitation settings")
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

// discardCalendarAction drops a held invitation action the user does not want.
func (s *Server) discardCalendarAction(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.calendarInstance(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("action"), 10, 64)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "bad action id")
		return
	}
	if err := s.d.Calendar.Discard(r.Context(), cur.ID, id); err != nil {
		s.fail(w, http.StatusNotFound, "that action is not waiting any more")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// redactCalendarAction scrubs plugin- or provider-derived text from one
// calendar action: the detail, the raw arguments and the summary built from
// them can all quote plugin or server words.
func redactCalendarAction(s *Server, a *calendar.Action) {
	a.Detail = s.redact(a.Detail)
	a.Args = s.redact(a.Args)
	a.Summary = s.redact(a.Summary)
}

// inviteView is one held invitation action as the approval prompt shows it.
type inviteView struct {
	calendar.Action
	Calendar string `json:"calendar"`
}

// getCalendarInvites lists invitation actions waiting for the user to approve
// their attendees as contacts.
func (s *Server) getCalendarInvites(w http.ResponseWriter, r *http.Request) {
	held, err := s.d.Calendar.Held(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read invitations")
		return
	}
	out := make([]inviteView, 0, len(held))
	for _, a := range held {
		redactCalendarAction(s, &a)
		name := a.InstanceID
		if in, err := s.instanceOf(r.Context(), a.InstanceID, calendar.Adapter); err == nil {
			name = in.Name
		}
		out = append(out, inviteView{Action: a, Calendar: name})
	}
	s.json(w, http.StatusOK, map[string]any{"invites": out})
}

// approveCalendarInvite approves the attendees of a held action and lets it run.
func (s *Server) approveCalendarInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusBadRequest, "bad invitation id")
		return
	}
	switch err := s.d.Calendar.ApproveHeld(r.Context(), id); {
	case errors.Is(err, calendar.ErrNotFound):
		s.fail(w, http.StatusNotFound, "that invitation is not waiting any more")
	case errors.Is(err, calendar.ErrContactBlocked):
		s.fail(w, http.StatusConflict, "an attendee is blocked; unblock them in Contacts or discard the invitation")
	case err != nil:
		s.fail(w, http.StatusInternalServerError, "could not approve the attendees")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// discardCalendarInvite drops a held action from the approval prompt.
func (s *Server) discardCalendarInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusBadRequest, "bad invitation id")
		return
	}
	a, err := s.d.Calendar.Held(r.Context())
	if err == nil {
		err = calendar.ErrNotFound
		for _, h := range a {
			if h.ID == id {
				err = s.d.Calendar.Discard(r.Context(), h.InstanceID, id)
			}
		}
	}
	if err != nil {
		s.fail(w, http.StatusNotFound, "that invitation is not waiting any more")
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
	_, _ = s.d.Calendar.Probe(r.Context(), cur.ID) // refreshes the "server sends invitations" finding
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s.redact(out)))
}
