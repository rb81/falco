// This file serves the channel API: messaging accounts (instances of any
// channel plugin), the contact book, held and logged messages, and timers.
// Like the calendar API it knows no provider: settings follow the plugin's
// declared schema, and the access level decides which tools agents get.
// Only the user, through these endpoints, can approve or block a contact or
// release a held message. Secret settings are write-only.
package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/fileaccess"
	"falco/internal/orchestrator"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/storage"
	"falco/internal/timers"
	"falco/internal/workspaces"
)

// channelRoutes registers the channel, message and timer endpoints.
func (s *Server) channelRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/channels", s.getChannels)
	m.HandleFunc("POST /api/channels", s.createChannel)
	m.HandleFunc("PUT /api/channels/{id}", s.updateChannel)
	m.HandleFunc("DELETE /api/channels/{id}", s.deleteChannel)
	m.HandleFunc("POST /api/channels/{id}/test", s.testChannel)
	m.HandleFunc("GET /api/channel-messages", s.getChannelMessages)
	m.HandleFunc("POST /api/channel-messages/{id}/release", s.releaseMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/discard", s.discardMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/archive", s.archiveMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/unarchive", s.unarchiveMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/trash", s.trashMessage)
	m.HandleFunc("POST /api/channel-messages/{id}/restore", s.restoreMessage)
	m.HandleFunc("DELETE /api/channel-messages/{id}", s.hardDeleteMessage)
	m.HandleFunc("GET /api/timers", s.getTimers)
	m.HandleFunc("DELETE /api/timers/{id}", s.cancelTimer)
	m.HandleFunc("POST /api/timers/{id}/delete", s.deleteTimer)
	m.HandleFunc("POST /api/timers/{id}/replacement-preview", s.previewTimerReplacement)
	m.HandleFunc("POST /api/timers/{id}/replace", s.replaceTimer)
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
		v, err := s.loadAccount(r, in)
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
	v, _ := s.loadAccount(r, got)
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
	v, err := s.loadAccount(r, got)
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

// pathID parses the {id} path value.
func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// getChannelMessages lists the message log, optionally by plugin, status or
// Mailbox box (inbox, sent, archive, trash — see boxSQL in the channel
// store). The plain listing without a box is what the Review page and the
// chats use.
func (s *Server) getChannelMessages(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Channel.Records().ListMessages(r.Context(), r.URL.Query().Get("plugin_id"), r.URL.Query().Get("status"), r.URL.Query().Get("box"), listLimit(r))
	if err != nil {
		if errors.Is(err, channel.ErrUnknownBox) {
			s.fail(w, http.StatusBadRequest, "unknown mailbox box")
			return
		}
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
	for i := range list {
		list[i] = safeScheduledMessage(list[i])
		// Delivery details can quote plugin or provider words, so they get
		// the same known-secret scrub the timers listing applies.
		list[i].Detail = s.redact(list[i].Detail)
	}
	s.json(w, http.StatusOK, map[string]any{"messages": list})
}

// safeScheduledMessage hides untrusted delivery details and provider replies.
func safeScheduledMessage(m channel.Message) channel.Message {
	if m.TimerID != 0 || m.TimerRunAt != "" {
		m.Detail = ""
		m.ProviderRef = ""
	}
	return m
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
		c, _, err := store.Contacts.Touch(ctx, m.PluginID, m.InstanceID, rc.IdentifierType, rc.Identifier, "", contacts.SourceOutbound)
		if err != nil {
			return err
		}
		if c.Status == channel.StatusPending {
			if err := store.Contacts.SetDetail(ctx, c.ID, channel.StatusApproved, false); err != nil {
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
		case errors.Is(err, channel.ErrFileChanged):
			code, msg = http.StatusConflict, "an attachment changed; discard this message and create a new send request to approve the new file"
		case errors.Is(err, fileaccess.ErrNotFound):
			code, msg = http.StatusConflict, "an attachment source was deleted; create a new send request with an available file"
		case errors.Is(err, fileaccess.ErrUnavailable):
			code, msg = http.StatusConflict, "an attachment original is unavailable; choose a file whose original was retained"
		case errors.Is(err, channel.ErrToolDenied), errors.Is(err, channel.ErrToolChanged):
			code, msg = http.StatusConflict, "this account no longer has approved sending access; review its settings before releasing this message"
		case len(m.Attachments) > 0 && errors.Is(err, channel.ErrUnsupported):
			code, msg = http.StatusConflict, "this account does not support this send; review its settings and plugin before creating a new request"
		case len(m.Attachments) > 0 && (errors.Is(err, fileaccess.ErrInvalid) || errors.Is(err, channel.ErrInvalidArguments)):
			code, msg = http.StatusConflict, "this send has invalid references or arguments; check the files and account settings before creating a new request"
		case errors.Is(err, channel.ErrNotReleasable):
			code, msg = http.StatusConflict, "the message cannot be released; check Review and Contacts"
		case errors.Is(err, channel.ErrDisabled):
			code, msg = http.StatusConflict, "the account is disabled or unavailable; check its settings"
		case errors.Is(err, channel.ErrUncertain):
			msg = "delivery is uncertain; check before sending again"
		case errors.Is(err, channel.ErrAuth):
			msg = "the server rejected the login details"
		}
		s.fail(w, code, msg)
		return
	}
	got, err := s.d.Channel.Records().GetMessage(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "the message was handled but its log could not be read; check its status before trying again")
		return
	}
	s.json(w, http.StatusOK, safeScheduledMessage(got))
}

// discardMessage drops a held message without sending it.
func (s *Server) discardMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.d.Channel.Records().GetMessage(r.Context(), id); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Discard(r.Context(), id); err != nil {
		s.fail(w, http.StatusConflict, "the message is no longer held or quarantined")
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, safeScheduledMessage(got))
}

// archiveMessage files a message into the Archive. Archiving is
// organizational only: the message stays visible to the agent and searchable.
func (s *Server) archiveMessage(w http.ResponseWriter, r *http.Request) {
	s.setArchived(w, r, true)
}

// unarchiveMessage returns an archived message to its box.
func (s *Server) unarchiveMessage(w http.ResponseWriter, r *http.Request) {
	s.setArchived(w, r, false)
}

// setArchived runs the archive or unarchive action and answers with the
// message, like the release and discard handlers do. A message already filed
// the same way, or sitting in the Trash, answers 409.
func (s *Server) setArchived(w http.ResponseWriter, r *http.Request, archived bool) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.d.Channel.Records().GetMessage(r.Context(), id); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().SetArchived(r.Context(), id, archived); err != nil {
		if errors.Is(err, channel.ErrNotFound) {
			s.fail(w, http.StatusConflict, "the message is already filed that way or sits in the Trash")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not update the message")
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, safeScheduledMessage(got))
}

// trashMessage moves a message to the Trash. Inbound mail takes its linked
// chat with it when that chat is an unpublished Back Office chat: the chat is
// deleted through the loop — the same path as a user deletion — before the
// message is trashed, so a busy chat answers 409 and nothing is trashed. A
// promoted or otherwise kept chat is only unlinked. Sent mail never
// cascades: it keeps the chat its agent wrote it from.
func (s *Server) trashMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	m, err := s.d.Channel.Records().GetMessage(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if m.Direction == "in" && m.ConversationID != "" {
		cascade, err := s.unpublishedBackOfficeChat(r.Context(), m.ConversationID)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not check the linked chat")
			return
		}
		if cascade {
			// A chat that became busy or was promoted since the check is
			// skipped, not forced: nothing is trashed.
			switch err := s.d.Loop.Delete(r.Context(), m.ConversationID); {
			case err == nil:
			case errors.Is(err, orchestrator.ErrBusy):
				s.fail(w, http.StatusConflict, "the linked chat is busy; try again when it finishes")
				return
			case errors.Is(err, orchestrator.ErrConversationNotFound):
				// The chat is already gone; the trash below just unlinks.
			default:
				s.fail(w, http.StatusInternalServerError, "could not delete the linked chat")
				return
			}
		}
	}
	if err := s.d.Channel.Records().TrashMessage(r.Context(), id); err != nil {
		if errors.Is(err, channel.ErrNotFound) {
			s.fail(w, http.StatusConflict, "the message is already in the Trash")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not trash the message")
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, safeScheduledMessage(got))
}

// unpublishedBackOfficeChat reports whether the conversation is an
// unpublished chat of the system-owned Back Office workspace: still in that
// workspace (a user reply promotes a chat out of it) and holding no user
// message and no visible assistant reply — the same "unpublished" rule the
// Back Office prune sweeper uses. Any other chat is kept when its message is
// trashed and only unlinked.
func (s *Server) unpublishedBackOfficeChat(ctx context.Context, conversationID string) (bool, error) {
	bo, err := s.d.Workspaces.System(ctx)
	if errors.Is(err, workspaces.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var deletable int
	err = s.d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations c WHERE c.id = ? AND c.workspace_id = ?
		AND NOT EXISTS (SELECT 1 FROM conversation_turns t WHERE t.conversation_id = c.id AND t.kind = 'user' AND t.name = '')
		AND NOT EXISTS (SELECT 1 FROM conversation_turns t WHERE t.conversation_id = c.id AND t.kind = 'assistant' AND trim(t.content) <> 'NO_REPLY'))`,
		conversationID, bo.ID).Scan(&deletable)
	return deletable == 1, err
}

// restoreMessage returns a message from the Trash to its box. The chat link
// is not restored: a chat the trash cascade deleted stays deleted.
func (s *Server) restoreMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.d.Channel.Records().GetMessage(r.Context(), id); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().RestoreMessage(r.Context(), id); err != nil {
		if errors.Is(err, channel.ErrNotFound) {
			s.fail(w, http.StatusConflict, "the message is not in the Trash")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not restore the message")
		return
	}
	got, _ := s.d.Channel.Records().GetMessage(r.Context(), id)
	s.json(w, http.StatusOK, safeScheduledMessage(got))
}

// hardDeleteMessage deletes a message forever. Only a message already in the
// Trash can be deleted this way; anything else answers 409. The row, its file
// snapshots and its search rows go in one transaction, and approval receipts
// survive as the plain text references they are. The database is compacted
// afterwards so the deleted text does not linger in free pages (secure_delete
// is on), the same hygiene a chat deletion keeps.
func (s *Server) hardDeleteMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.d.Channel.Records().GetMessage(r.Context(), id); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().HardDeleteMessage(r.Context(), id); err != nil {
		if errors.Is(err, channel.ErrNotFound) {
			s.fail(w, http.StatusConflict, "only a message in the Trash can be deleted forever")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not delete the message")
		return
	}
	// The delete already committed, so a compaction failure is logged, not
	// reported as a failed delete.
	if err := storage.Compact(r.Context(), s.d.DB); err != nil {
		log.Printf("channel message delete: compact: %v", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// reminderText extracts a reminder timer's text from its stored arguments.
// Plugin action arguments are never read here.
func reminderText(args json.RawMessage) string {
	var a struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(args, &a) != nil {
		return ""
	}
	return a.Text
}

// getTimers lists timers, pending first.
func (s *Server) getTimers(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Timers.List(r.Context(), r.URL.Query().Get("pending") == "1", listLimit(r))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load timers")
		return
	}
	type timerView struct {
		timers.Timer
		ScheduledSend *channel.ScheduledView `json:"scheduled_send,omitempty"`
		Reminder      string                 `json:"reminder,omitempty"`
	}
	out := make([]timerView, 0, len(list))
	for _, timer := range list {
		timer.Detail = s.redact(timer.Detail)
		view := timerView{Timer: timer}
		if timer.InstanceID == "" {
			// A reminder's text is shown on the Timers page, redacted like detail.
			// Its raw arguments are not read by the page and stay out of the response.
			view.Reminder = s.redact(reminderText(timer.Args))
			view.Args = nil
		}
		if timer.InstanceID != "" && timer.Operation == channel.OpSend {
			_, err := s.instanceOf(r.Context(), timer.InstanceID, channel.Adapter)
			if err == nil {
				projected, err := s.d.Channel.ProjectTimer(r.Context(), timer)
				if err != nil {
					s.fail(w, http.StatusInternalServerError, "could not load scheduled message details")
					return
				}
				view.ScheduledSend = &projected
			}
		}
		out = append(out, view)
	}
	s.json(w, http.StatusOK, map[string]any{"timers": out})
}

// replacementIn contains a complete, explicitly reviewed replacement.
type replacementIn struct {
	AccountID   string          `json:"account_id"`
	Title       string          `json:"title"`
	LocalTime   string          `json:"local_time"`
	TimeZone    string          `json:"time_zone"`
	Fold        string          `json:"fold"`
	Message     json.RawMessage `json:"message"`
	Confirmed   bool            `json:"confirmed"`
	ReviewToken string          `json:"review_token"`
}

const (
	// replacementPreviewMaxBytes bounds the body of a replacement preview.
	replacementPreviewMaxBytes = 30 << 10
	// replacementMaxBytes leaves room above the argument limit for the
	// prepared file metadata and the review token a confirmed replacement
	// carries. The session gate applies the same limit (see uploadBodyLimit),
	// so the two readers never fight over a tighter inner cap.
	replacementMaxBytes = timers.MaxArgsBytes + 4096
)

// replacementSignature binds an expiring preview to its session and exact content.
func (s *Server) replacementSignature(r *http.Request, id int64, in replacementIn, runAt string, expires int64) ([]byte, error) {
	cookie, err := r.Cookie(s.cookie)
	if err != nil || cookie.Value == "" {
		return nil, errors.New("missing session")
	}
	var message any
	decoder := json.NewDecoder(bytes.NewReader(in.Message))
	decoder.UseNumber()
	if err := decoder.Decode(&message); err != nil {
		return nil, err
	}
	bound, err := json.Marshal(struct {
		ID      int64  `json:"id"`
		Session string `json:"session"`
		Expires int64  `json:"expires"`
		Account string `json:"account"`
		Title   string `json:"title"`
		Local   string `json:"local"`
		Zone    string `json:"zone"`
		Fold    string `json:"fold"`
		RunAt   string `json:"run_at"`
		Message any    `json:"message"`
	}{id, cookie.Value, expires, in.AccountID, in.Title, in.LocalTime, in.TimeZone, in.Fold, runAt, message})
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, s.reviewKey[:])
	_, _ = mac.Write(bound)
	return mac.Sum(nil), nil
}

// replacementToken creates a short-lived proof of the prepared review.
func (s *Server) replacementToken(r *http.Request, id int64, in replacementIn, runAt string) (string, error) {
	expires := time.Now().Add(10 * time.Minute).Unix()
	signature, err := s.replacementSignature(r, id, in, runAt, expires)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(expires, 10) + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// validReplacementToken rejects changed, expired, restarted or cross-session previews.
func (s *Server) validReplacementToken(r *http.Request, id int64, in replacementIn, runAt string) bool {
	parts := strings.Split(in.ReviewToken, ".")
	if len(parts) != 2 {
		return false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || expires <= time.Now().Unix() || expires > time.Now().Add(10*time.Minute).Unix() {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	want, err := s.replacementSignature(r, id, in, runAt, expires)
	return err == nil && hmac.Equal(signature, want)
}

// uniqueJSONValue rejects repeated object keys and excessive nesting before decoding.
func uniqueJSONValue(dec *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("JSON nesting too deep")
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		keys := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return errors.New("duplicate or invalid object key")
			}
			keys[name] = true
			if err := uniqueJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := uniqueJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON value")
	}
	_, err = dec.Token()
	return err
}

// replacementInput checks the old schedule and prepares the complete new payload.
func (s *Server) replacementInput(w http.ResponseWriter, r *http.Request) (timers.Timer, replacementIn, timers.CreateInput, bool) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return timers.Timer{}, replacementIn{}, timers.CreateInput{}, false
	}
	limit := int64(replacementPreviewMaxBytes)
	if strings.HasSuffix(r.URL.Path, "/replace") {
		// Prepared file metadata and the review token can enlarge a valid preview.
		limit = replacementMaxBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, "request too large")
		} else {
			s.fail(w, http.StatusBadRequest, "invalid request")
		}
		return timers.Timer{}, replacementIn{}, timers.CreateInput{}, false
	}
	if err := uniqueJSONValue(json.NewDecoder(bytes.NewReader(raw)), 0); err != nil {
		s.fail(w, http.StatusBadRequest, "invalid request body")
		return timers.Timer{}, replacementIn{}, timers.CreateInput{}, false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var in replacementIn
	if !s.readJSON(w, r, &in) {
		return timers.Timer{}, in, timers.CreateInput{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(in.Message, &fields); err != nil || fields == nil {
		s.fail(w, http.StatusBadRequest, "a message object is required")
		return timers.Timer{}, in, timers.CreateInput{}, false
	}
	for _, name := range []string{"recipients", "attachments"} {
		var encoded string
		if field, ok := fields[name]; ok && json.Unmarshal(field, &encoded) == nil {
			dec := json.NewDecoder(strings.NewReader(encoded))
			if err := uniqueJSONValue(dec, 0); err != nil {
				s.fail(w, http.StatusBadRequest, "invalid message array")
				return timers.Timer{}, in, timers.CreateInput{}, false
			}
			if _, err := dec.Token(); !errors.Is(err, io.EOF) {
				s.fail(w, http.StatusBadRequest, "invalid message array")
				return timers.Timer{}, in, timers.CreateInput{}, false
			}
		}
	}
	old, err := s.d.Timers.Get(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return old, in, timers.CreateInput{}, false
	}
	if old.Operation != channel.OpSend || old.InstanceID == "" {
		s.fail(w, http.StatusNotFound, "not found")
		return old, in, timers.CreateInput{}, false
	}
	projected, err := s.d.Channel.ProjectTimer(r.Context(), old)
	if err != nil || !projected.CanEdit {
		s.fail(w, http.StatusConflict, "this schedule can no longer be replaced")
		return old, in, timers.CreateInput{}, false
	}
	if _, err := s.instanceOf(r.Context(), in.AccountID, channel.Adapter); err != nil {
		s.fail(w, http.StatusBadRequest, "choose an available channel account")
		return old, in, timers.CreateInput{}, false
	}
	in.Title = strings.Join(strings.Fields(in.Title), " ")
	if in.Title == "" || len(in.Title) > timers.MaxTitle || !utf8.ValidString(in.Title) {
		s.fail(w, http.StatusBadRequest, "a title of at most 200 bytes is required")
		return old, in, timers.CreateInput{}, false
	}
	if in.TimeZone == "" {
		s.fail(w, http.StatusBadRequest, "an IANA time zone is required")
		return old, in, timers.CreateInput{}, false
	}
	resolved, err := s.d.Timers.ResolveLocal(in.LocalTime, in.TimeZone, in.Fold)
	if err != nil {
		msg := "choose a valid future local time, time zone and clock-change occurrence"
		switch {
		case errors.Is(err, timers.ErrLocalTimeGap):
			msg = "this local time does not exist because the clock changes; choose another time"
		case errors.Is(err, timers.ErrLocalTimeAmbiguous) && len(resolved.Candidates) == 2:
			msg = "choose first (" + resolved.Candidates[0].Format(time.RFC3339) + ") or second (" + resolved.Candidates[1].Format(time.RFC3339) + ")"
		case errors.Is(err, timers.ErrLocalTimeRange):
			msg = "choose a future time within 366 days"
		}
		s.fail(w, http.StatusBadRequest, msg)
		return old, in, timers.CreateInput{}, false
	}
	input := timers.CreateInput{ConversationID: old.ConversationID, InstanceID: in.AccountID, Operation: channel.OpSend,
		Title: in.Title, Args: in.Message, RunAt: resolved.RunAt, LocalTime: resolved.LocalTime, TimeZone: resolved.TimeZone, CreatedBy: "user"}
	return old, in, input, true
}

// previewTimerReplacement validates and displays the newly prepared snapshot.
func (s *Server) previewTimerReplacement(w http.ResponseWriter, r *http.Request) {
	old, request, in, ok := s.replacementInput(w, r)
	if !ok {
		return
	}
	prepared, err := s.d.Channel.Prepare(r.Context(), in.InstanceID, in.Operation, in.Args)
	if err != nil {
		s.fail(w, http.StatusBadRequest, "the account, recipients or attachments cannot be used; check their settings and try again")
		return
	}
	if len(prepared.Args) > timers.MaxArgsBytes {
		s.fail(w, http.StatusBadRequest, "the prepared message is too large")
		return
	}
	request.Title, request.Message = in.Title, prepared.Args
	token, err := s.replacementToken(r, old.ID, request, in.RunAt.UTC().Format(time.RFC3339))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not prepare this review")
		return
	}
	view, err := s.d.Channel.ProjectTimer(r.Context(), timers.Timer{InstanceID: in.InstanceID, Operation: in.Operation,
		Args: prepared.Args, Status: timers.StatusPending, RunAt: in.RunAt.UTC().Format("2006-01-02T15:04:05Z")})
	if err != nil {
		s.fail(w, http.StatusBadRequest, "could not prepare this message")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"message": json.RawMessage(prepared.Args), "schedule": view, "run_at": in.RunAt, "title": in.Title, "review_token": token})
}

// replaceTimer creates the reviewed version only if the original is still pending.
func (s *Server) replaceTimer(w http.ResponseWriter, r *http.Request) {
	old, request, in, ok := s.replacementInput(w, r)
	if !ok {
		return
	}
	if !request.Confirmed || !s.validReplacementToken(r, old.ID, request, in.RunAt.UTC().Format(time.RFC3339)) {
		s.fail(w, http.StatusBadRequest, "review and confirm the complete replacement")
		return
	}
	timer, err := s.d.Timers.Replace(r.Context(), old.ID, in)
	if err != nil {
		if errors.Is(err, timers.ErrNotFound) {
			s.fail(w, http.StatusConflict, "this schedule can no longer be replaced")
		} else {
			s.fail(w, http.StatusBadRequest, "the replacement was not saved; check the time, account, recipients and attachments")
		}
		return
	}
	s.json(w, http.StatusCreated, map[string]any{"id": timer.ID, "run_at": timer.RunAt})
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
			// An id that exists but is not pending is a conflict; an unknown id is not found.
			if _, gerr := s.d.Timers.Get(r.Context(), id); errors.Is(gerr, timers.ErrNotFound) {
				s.fail(w, http.StatusNotFound, "not found")
				return
			}
			s.fail(w, http.StatusConflict, "this timer cannot be cancelled in its current state")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not cancel the timer")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteTimer hard-deletes a timer that is not running, with its history.
// Only the owner may do this; the agent archives instead (cancel).
func (s *Server) deleteTimer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Timers.Delete(r.Context(), id); err != nil {
		if errors.Is(err, timers.ErrNotFound) {
			s.fail(w, http.StatusNotFound, "not found")
			return
		}
		if errors.Is(err, timers.ErrInvalid) {
			s.fail(w, http.StatusConflict, "a running timer cannot be deleted")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not delete the timer")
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
		if to, err = contacts.NormalizeIdentifier(p.Meta.Identifiers[0], in.Recipient); err != nil {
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
