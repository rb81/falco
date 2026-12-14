// This file serves the channel API: messaging accounts (instances of any
// channel plugin), the contact book, held and logged messages, and timers.
// Like the calendar API it knows no provider: settings follow the plugin's
// declared schema, and the access level decides which tools agents get.
// Only the user, through these endpoints, can approve or block a contact or
// release a held message. Secret settings are write-only.
package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"falco/internal/channel"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/timers"
)

// channelRoutes registers the channel, contact, message and timer endpoints.
func (s *Server) channelRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/channels", s.getChannels)
	m.HandleFunc("POST /api/channels", s.createChannel)
	m.HandleFunc("PUT /api/channels/{id}", s.updateChannel)
	m.HandleFunc("DELETE /api/channels/{id}", s.deleteChannel)
	m.HandleFunc("POST /api/channels/{id}/test", s.testChannel)
	m.HandleFunc("GET /api/contacts", s.getContacts)
	m.HandleFunc("POST /api/contacts", s.createContact)
	m.HandleFunc("PUT /api/contacts/{id}", s.updateContact)
	m.HandleFunc("DELETE /api/contacts/{id}", s.deleteContact)
	m.HandleFunc("GET /api/channel-messages", s.getChannelMessages)
	m.HandleFunc("POST /api/channel-messages/{id}/release", s.releaseMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/discard", s.discardMessage)
	m.HandleFunc("GET /api/timers", s.getTimers)
	m.HandleFunc("DELETE /api/timers/{id}", s.cancelTimer)
}

// channelView is one messaging account with its level, health and tools.
type channelView struct {
	calendarView
	// ReceiveOnly accounts only fetch mail; they have no send tool.
	ReceiveOnly bool `json:"receive_only,omitempty"`
	// ReceiveError is the latest problem fetching messages, or empty.
	ReceiveError string `json:"receive_error,omitempty"`
}

// channelAccessLevels lists the channel access levels, least access first.
func channelAccessLevels() []accessView {
	out := []accessView{}
	for _, l := range pluginmeta.AccessLevels(channel.Adapter) {
		out = append(out, accessView{Name: l.Name, Label: l.Label, Description: l.Description})
	}
	return out
}

// channelInstance loads a channel instance by path id or writes a 404.
func (s *Server) channelInstance(w http.ResponseWriter, r *http.Request) (plugins.Instance, bool) {
	inst, err := s.instanceOf(r.Context(), r.PathValue("id"), channel.Adapter)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, false
	}
	return inst, true
}

// getChannels lists messaging accounts, the installed channel plugins with
// their settings schema, and the access levels on offer.
func (s *Server) getChannels(w http.ResponseWriter, r *http.Request) {
	all, err := s.instancesOfAdapter(r.Context(), channel.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load channels")
		return
	}
	kinds, err := s.pluginViews(r.Context(), channel.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load channels")
		return
	}
	out := []channelView{}
	for _, in := range all {
		v, err := s.loadCalendar(r, in)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load channels")
			return
		}
		cv := channelView{calendarView: v}
		if p, err := s.d.Plugins.GetPlugin(r.Context(), in.PluginID, in.PluginVersion); err == nil && p.Meta.Inbound != nil {
			cv.ReceiveOnly = p.Meta.Inbound.ReceiveOnly
			if s.d.Receiver != nil {
				cv.ReceiveError = s.d.Receiver.LastError(in.ID)
			}
		}
		out = append(out, cv)
	}
	s.json(w, http.StatusOK, map[string]any{
		"channels": out, "plugins": kinds, "access_levels": channelAccessLevels(), "default_access": pluginmeta.DefaultAccess(channel.Adapter),
	})
}

// createChannel adds a messaging account. An empty access level means the
// least access. Tools appear as soon as the account is saved.
func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval of the server are required")
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(channel.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	p, err := s.pluginFor(r.Context(), channel.Adapter, in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: in.Settings, Access: in.Access, ApprovePermissions: true,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if err := s.d.Channel.Sync(r.Context(), inst.ID); err != nil {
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

// updateChannel changes an account's name, settings, access level or toggle.
// A new access level takes effect at once.
func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.channelInstance(w, r)
	if !ok {
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(channel.Adapter, in.Access) {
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
	if _, err := s.d.Plugins.UpdateSettings(r.Context(), cur.ID, settings, in.ClearSecrets, nil, nil); err != nil {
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
		if err := s.d.Channel.Sync(r.Context(), cur.ID); err != nil {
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
		s.fail(w, http.StatusInternalServerError, "could not load channel")
		return
	}
	s.json(w, http.StatusOK, v)
}

// deleteChannel removes an account, its tools and its stored secrets. Its
// contacts and message log stay.
func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.channelInstance(w, r)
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

// listLimit reads an optional ?limit= value, bounded to 1..500.
func listLimit(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 || n > 500 {
		return 200
	}
	return n
}

// getContacts lists contacts, optionally for one plugin or status. Contacts
// of a plugin that is no longer installed are still listed.
func (s *Server) getContacts(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Channel.Records().ListContacts(r.Context(), r.URL.Query().Get("plugin_id"), r.URL.Query().Get("status"), listLimit(r))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load contacts")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"contacts": list})
}

// contactIn is the body of contact create and update requests.
type contactIn struct {
	InstanceID string `json:"instance_id"`
	Identifier string `json:"identifier"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	IsApprover bool   `json:"is_approver"`
}

// createContact adds an approved contact for a messaging account. The contact
// is linked to the account's plugin and uses the plugin's first identifier type.
func (s *Server) createContact(w http.ResponseWriter, r *http.Request) {
	var in contactIn
	if !s.readJSON(w, r, &in) {
		return
	}
	inst, err := s.instanceOf(r.Context(), in.InstanceID, channel.Adapter)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "choose one of your messaging accounts")
		return
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), inst.PluginID, inst.PluginVersion)
	if err != nil || len(p.Meta.Identifiers) == 0 {
		s.fail(w, http.StatusBadRequest, "this account cannot have contacts")
		return
	}
	typ := p.Meta.Identifiers[0]
	id, err := channel.NormalizeIdentifier(typ, in.Identifier)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "that is not a valid "+typ)
		return
	}
	c, _, err := s.d.Channel.Records().Touch(r.Context(), p.ID, inst.ID, typ, id, in.Name, "user")
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not save the contact")
		return
	}
	// An existing contact keeps its status unless the user asked for one.
	if c.Status != channel.StatusApproved || in.IsApprover {
		if err := s.d.Channel.Records().SetContact(r.Context(), c.ID, channel.StatusApproved, in.IsApprover); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not save the contact")
			return
		}
	}
	got, _ := s.d.Channel.Records().GetContact(r.Context(), c.ID)
	s.json(w, http.StatusCreated, got)
}

// pathID parses the {id} path value.
func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// updateContact sets a contact's status (pending, approved, blocked) and
// whether it may approve things.
func (s *Server) updateContact(w http.ResponseWriter, r *http.Request) {
	var in contactIn
	id, ok := pathID(r)
	if !ok || !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Channel.Records().SetContact(r.Context(), id, in.Status, in.IsApprover)
	switch {
	case errors.Is(err, channel.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
		return
	case err != nil:
		s.fail(w, http.StatusBadRequest, "status must be pending, approved or blocked")
		return
	}
	got, _ := s.d.Channel.Records().GetContact(r.Context(), id)
	s.json(w, http.StatusOK, got)
}

// deleteContact removes a contact. Logged messages keep their copy.
func (s *Server) deleteContact(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().DeleteContact(r.Context(), id); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getChannelMessages lists the message log, optionally by plugin or status
// (for example "held" for messages waiting for the user).
func (s *Server) getChannelMessages(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Channel.Records().ListMessages(r.Context(), r.URL.Query().Get("plugin_id"), r.URL.Query().Get("status"), listLimit(r))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load messages")
		return
	}
	// conversation_id keeps only the messages written for one chat.
	if conv := r.URL.Query().Get("conversation_id"); conv != "" {
		kept := list[:0]
		for _, m := range list {
			if m.ConversationID == conv {
				kept = append(kept, m)
			}
		}
		list = kept
	}
	s.json(w, http.StatusOK, map[string]any{"messages": list})
}

// releaseIn is the body of a release request.
type releaseIn struct {
	// ApproveRecipients also approves every recipient that is still pending, so
	// one click can approve the people and send the message. Blocked contacts
	// are never approved this way.
	ApproveRecipients bool `json:"approve_recipients"`
}

// approvePending approves the pending recipients of a message.
func (s *Server) approvePending(ctx context.Context, m channel.Message) error {
	store := s.d.Channel.Records()
	for _, rc := range m.Recipients {
		c, _, err := store.Touch(ctx, m.PluginID, m.InstanceID, rc.IdentifierType, rc.Identifier, "", "outbound")
		if err != nil {
			return err
		}
		if c.Status == channel.StatusPending {
			if err := store.SetContact(ctx, c.ID, channel.StatusApproved, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// releaseMessage sends a held message once the user says so.
func (s *Server) releaseMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	var in releaseIn
	if !ok || !s.readJSON(w, r, &in) {
		return
	}
	m, err := s.d.Channel.Records().GetMessage(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if in.ApproveRecipients {
		if err := s.approvePending(r.Context(), m); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not approve the recipients")
			return
		}
	}
	if err := s.d.Channel.Release(r.Context(), id); err != nil {
		code, msg := http.StatusBadGateway, "the message could not be sent; see its status in the log"
		switch {
		case errors.Is(err, channel.ErrNotReleasable), errors.Is(err, channel.ErrDisabled):
			code, msg = http.StatusConflict, strings.TrimPrefix(err.Error(), "channel: ")
		case errors.Is(err, channel.ErrUncertain):
			msg = "delivery is uncertain; check before sending again"
		case errors.Is(err, channel.ErrAuth):
			msg = "the server rejected the login details"
		}
		s.fail(w, code, msg)
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, got)
}

// discardMessage drops a held message without sending it.
func (s *Server) discardMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Discard(r.Context(), id); err != nil {
		s.fail(w, http.StatusConflict, "the message is no longer held or quarantined")
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, got)
}

// getTimers lists timers, pending first.
func (s *Server) getTimers(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Timers.List(r.Context(), r.URL.Query().Get("pending") == "1", listLimit(r))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load timers")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"timers": list})
}

// cancelTimer stops a pending timer.
func (s *Server) cancelTimer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Timers.Cancel(r.Context(), id); err != nil {
		if errors.Is(err, timers.ErrNotFound) {
			s.fail(w, http.StatusConflict, "only pending timers can be cancelled")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not cancel the timer")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testIn is the body of a connection test: the address that receives it.
type testIn struct {
	Recipient string `json:"recipient"`
}

// testChannel sends one test message to an address the user typed and
// remembers the result for the status light. The failure text is plain and
// never includes secrets.
func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	// A receive-only account is checked with no body at all.
	var in testIn
	if r.ContentLength != 0 && !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.channelInstance(w, r)
	if !ok {
		return
	}
	if !cur.Enabled {
		s.fail(w, http.StatusConflict, "the account is switched off")
		return
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), cur.PluginID, cur.PluginVersion)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "this account cannot be tested")
		return
	}
	// A receive-only account just checks the login; it has nobody to send to.
	to := ""
	if p.Meta.Inbound == nil || !p.Meta.Inbound.ReceiveOnly {
		if len(p.Meta.Identifiers) == 0 {
			s.fail(w, http.StatusBadRequest, "this account cannot send messages")
			return
		}
		if to, err = channel.NormalizeIdentifier(p.Meta.Identifiers[0], in.Recipient); err != nil {
			s.fail(w, http.StatusBadRequest, "enter a valid "+p.Meta.Identifiers[0]+" to receive the test")
			return
		}
	}
	if _, err := s.d.Channel.Test(r.Context(), cur.ID, to); err != nil {
		msg, code := "the server could not be reached or gave an invalid reply", http.StatusBadGateway
		switch {
		case errors.Is(err, channel.ErrAuth):
			msg = "the server rejected the login details"
		case errors.Is(err, channel.ErrRejected):
			msg = "the server refused the message or the address"
		case errors.Is(err, channel.ErrUnsupported):
			msg = "the server does not support the required security or login method"
		case errors.Is(err, channel.ErrRateLimited):
			msg = "the server is rate limiting requests; try again later"
		case errors.Is(err, channel.ErrUncertain), errors.Is(err, channel.ErrTimeout):
			msg = "no clear answer came back; check the inbox before trying again"
		case errors.Is(err, channel.ErrInvalidArguments):
			code, msg = http.StatusBadRequest, "the address is not valid"
		}
		// The plugin's own short reason (for example "TLS handshake failed")
		// helps the user fix a wrong port or security setting. It is one
		// bounded line and never holds a secret, which plugins cannot see.
		if d := channelDetail(err); d != "" && code != http.StatusBadRequest {
			msg += ": " + d
		}
		s.setHealth(cur.ID, "error", msg)
		s.fail(w, code, msg)
		return
	}
	s.setHealth(cur.ID, "ok", "")
	s.json(w, http.StatusOK, map[string]any{"sent_to": to, "checked": to == ""})
}

// channelDetail returns the short reason behind a channel error, without the
// package's own wording, or "" when there is none.
func channelDetail(err error) string {
	text := err.Error()
	for _, base := range []error{channel.ErrServer, channel.ErrMalformed, channel.ErrRejected, channel.ErrUnsupported, channel.ErrAuth, channel.ErrUncertain} {
		if rest, ok := strings.CutPrefix(text, base.Error()); ok {
			return strings.TrimSpace(strings.TrimPrefix(rest, ":"))
		}
	}
	return ""
}
