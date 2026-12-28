// This file serves the chat API: conversations, messages, the live event
// stream (Server-Sent Events) and recovery of a conversation that needs
// review. Everything shown to the browser is redacted first.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"falco/internal/attachments"
	"falco/internal/autopilot"
	"falco/internal/deletion"
	"falco/internal/inbox"
	"falco/internal/orchestrator"
	"falco/internal/storage"
)

const (
	// maxMessageBytes is the longest chat message accepted.
	maxMessageBytes = 8192
	// pollInterval is how often a stream checks the database for new messages.
	pollInterval = 750 * time.Millisecond
	// heartbeatEvery keeps idle streams alive through proxies.
	heartbeatEvery = 15 * time.Second
	// historyPage is the most messages returned or streamed at once.
	historyPage = 100
	// maxConversations caps the ordinary and Back Office lists separately.
	maxConversations = 50
)

// conversationID matches the 32-hex identifiers the inbox creates.
var conversationID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// chatRoutes registers the chat endpoints.
func (s *Server) chatRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/conversations", s.listConversations)
	m.HandleFunc("POST /api/conversations", s.newConversation)
	m.HandleFunc("GET /api/conversations/{id}/messages", s.getMessages)
	m.HandleFunc("POST /api/conversations/{id}/messages", s.postMessage)
	m.HandleFunc("POST /api/conversations/{id}/continue", s.continueRun)
	m.HandleFunc("POST /api/conversations/{id}/resolve", s.resolve)
	m.HandleFunc("GET /api/conversations/{id}/stream", s.stream)
	m.HandleFunc("POST /api/conversations/{id}/stop", s.stopRun)
	m.HandleFunc("GET /api/conversations/{id}/autopilot", s.getAutopilot)
	m.HandleFunc("PUT /api/conversations/{id}/autopilot", s.putAutopilot)
	m.HandleFunc("PUT /api/conversations/{id}", s.renameConversation)
	m.HandleFunc("DELETE /api/conversations/{id}", s.deleteConversation)
	m.HandleFunc("POST /api/conversations/bulk/delete", s.deleteConversations)
	m.HandleFunc("GET /api/deletions", s.listDeletions)
	m.HandleFunc("GET /api/deletions/leftover", s.leftover)
	m.HandleFunc("POST /api/deletions/leftover", s.cleanLeftover)
	m.HandleFunc("GET /api/deletions/{id}", s.getDeletion)
	m.HandleFunc("POST /api/deletions/{id}/cancel", s.cancelDeletion)
	m.HandleFunc("POST /api/conversations/{id}/rewind", s.rewind)
}

// messageJSON is one chat message. Untrusted marks worker output, which the
// UI must show as quoted data.
type messageJSON struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	Content   string `json:"content"`
	Untrusted bool   `json:"untrusted,omitempty"`
	// Thoughts is the agent's stored reasoning for this turn. It is filled only
	// while the user has chosen to see thoughts.
	Thoughts string `json:"thoughts,omitempty"`
	// Attachments are the files sent with a user message.
	Attachments []attachmentJSON `json:"attachments,omitempty"`
}

// pendingJSON is a message the user sent that the orchestrator has not read yet.
type pendingJSON struct {
	ID          int64            `json:"id"`
	Content     string           `json:"content"`
	Attachments []attachmentJSON `json:"attachments,omitempty"`
}

// convID validates the path id and checks the conversation exists.
func (s *Server) convID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !conversationID.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return "", false
	}
	if _, err := s.d.Loop.Status(r.Context(), id); err != nil {
		if errors.Is(err, orchestrator.ErrConversationNotFound) {
			s.fail(w, http.StatusNotFound, "not found")
		} else {
			s.fail(w, http.StatusInternalServerError, "could not load conversation")
		}
		return "", false
	}
	return id, true
}

// queueReply commits the user message, its files and any Back Office promotion together.
func (s *Server) queueReply(ctx context.Context, conversationID, text string, ids []string) (int64, error) {
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	msgID, err := inbox.SendTx(ctx, tx, inbox.Conversation(conversationID), text)
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		if err := attachments.Link(ctx, tx, conversationID, ids, msgID); err != nil {
			return 0, err
		}
	}
	if s.d.Workspaces != nil {
		if _, err := s.d.Workspaces.PromoteTx(ctx, tx, conversationID); err != nil {
			return 0, err
		}
	}
	return msgID, tx.Commit()
}

// filesFor looks up the attachments of the given inbox messages. A lookup
// failure only hides the file chips; the messages themselves still show.
func (s *Server) filesFor(ctx context.Context, ids []int64) map[int64][]attachmentJSON {
	out := map[int64][]attachmentJSON{}
	if s.d.Attachments == nil || len(ids) == 0 {
		return out
	}
	found, err := s.d.Attachments.ForInbox(ctx, ids)
	if err != nil {
		return out
	}
	for id, list := range found {
		for _, a := range list {
			out[id] = append(out[id], s.toAttachmentJSON(a))
		}
	}
	return out
}

// toMessages converts and redacts stored messages. The note that tells the
// agent about attached files is hidden; the files show as chips instead.
func (s *Server) toMessages(ctx context.Context, conversationID string, in []orchestrator.ConversationMessage) []messageJSON {
	var ids []int64
	for _, m := range in {
		if m.InboxID != 0 && m.Kind == "user" {
			ids = append(ids, m.InboxID)
		}
	}
	files := s.filesFor(ctx, ids)
	thoughts := s.thoughtsFor(ctx, conversationID, in)
	out := make([]messageJSON, 0, len(in))
	for _, m := range in {
		if m.Kind == "assistant" && quietReply(m.Content) {
			continue
		}
		content := m.Content
		var list []attachmentJSON
		if m.Kind == "user" && m.InboxID != 0 && len(files[m.InboxID]) > 0 {
			content, list = attachments.StripNote(content), files[m.InboxID]
		}
		out = append(out, messageJSON{ID: m.ID, Kind: m.Kind, Name: m.Name, Content: s.redact(content), Attachments: list, Thoughts: s.redact(thoughts[m.ID]),
			Untrusted: m.Kind == "worker_completion" || m.Kind == "event" || m.Kind == "tool"})
	}
	return out
}

// quietReply reports whether an assistant reply is the agreed sentinel for
// "nothing to tell the user", which is never shown.
func quietReply(content string) bool { return strings.TrimSpace(content) == noReply }

// noReply is what the agent answers to an event that needs no message to the user.
const noReply = orchestrator.NoReply

// toPending converts and redacts waiting messages.
func (s *Server) toPending(ctx context.Context, in []inbox.Message) []pendingJSON {
	ids := make([]int64, 0, len(in))
	for _, m := range in {
		ids = append(ids, m.ID)
	}
	files := s.filesFor(ctx, ids)
	out := make([]pendingJSON, 0, len(in))
	for _, m := range in {
		content := m.Content
		if len(files[m.ID]) > 0 {
			content = attachments.StripNote(content)
		}
		out = append(out, pendingJSON{ID: m.ID, Content: s.redact(content), Attachments: files[m.ID]})
	}
	return out
}

// chatTitleSQL prefers the saved title, then the first visible message.
const chatTitleSQL = `COALESCE(NULLIF(c.title, ''), (SELECT substr(t.content, 1, 80)
	FROM conversation_turns t WHERE t.conversation_id = c.id
	AND t.kind IN ('user', 'assistant') AND t.name = ''
	AND (t.kind <> 'assistant' OR trim(t.content, ` + storage.SQLTrimSpaceChars + `) <> '` + noReply + `')
	ORDER BY t.id LIMIT 1), '')`

// chatTitle loads the display title without applying sidebar filters or limits.
func (s *Server) chatTitle(ctx context.Context, id string) (string, error) {
	var title string
	err := s.d.DB.QueryRowContext(ctx, `SELECT `+chatTitleSQL+` FROM conversations c WHERE c.id = ?`, id).Scan(&title)
	return s.redact(title), err
}

// listConversations lists conversations, most recently active first. Each has
// a display state for the sidebar icon:
//
//	working    the agent is answering now
//	background workers are busy for this chat
//	needs_you  an interrupted action needs the user's decision
//	attention  there is something new the user has not seen (outcome "failed"
//	           means the last run ended in an error)
//	idle       nothing to do
//
// A chat that only holds an event (a trigger's working chat) is listed only
// inside the Back Office workspace; anywhere else it stays hidden until the
// agent or the user said something in it. Chats of a hidden workspace are
// never listed.
func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	// Looked up first: the database has one connection, so no other query may run while rows are open.
	_, byChat := s.activeTasks(r.Context())
	// The Back Office workspace shows its working chats (event-only chats the
	// hide rule below would otherwise drop); everywhere else they stay hidden.
	backOfficeID := ""
	if s.d.Workspaces != nil {
		if bo, err := s.d.Workspaces.System(r.Context()); err == nil {
			backOfficeID = bo.ID
		}
	}
	// The title is the one the user chose, or else the start of the chat's
	// first visible message — a user message or an assistant reply, never a
	// tool call's arguments or the quiet NO_REPLY sentinel — so a chat the
	// agent opened with its one message to the user keeps the start of that
	// message as its name even when no user message exists yet.
	rows, err := s.d.DB.QueryContext(r.Context(), `WITH visible AS (SELECT c.id, c.created_at, `+chatTitleSQL+` AS title,
		COALESCE(r.state, 'idle') AS state, COALESCE(r.outcome, '') AS outcome,
		COALESCE((SELECT max(t.created_at) FROM conversation_turns t WHERE t.conversation_id = c.id), c.created_at) AS activity,
		COALESCE((SELECT max(t.id) FROM conversation_turns t WHERE t.conversation_id = c.id AND t.kind = 'assistant' AND trim(t.content, `+storage.SQLTrimSpaceChars+`) <> ?), 0) AS reply_id,
		COALESCE(sn.turn_id, 0) AS seen_id, c.workspace_id
		FROM conversations c LEFT JOIN conversation_runs r ON r.conversation_id = c.id
		LEFT JOIN conversation_seen sn ON sn.conversation_id = c.id
		WHERE NOT EXISTS (SELECT 1 FROM deletion_items d WHERE d.conversation_id = c.id AND d.state = 'pending')
		AND NOT EXISTS (SELECT 1 FROM workspaces w WHERE w.id = c.workspace_id AND w.hidden = 1)
		AND NOT (
			EXISTS (SELECT 1 FROM inbox_messages e WHERE e.conversation_id = c.id AND e.event = 1)
			AND NOT EXISTS (SELECT 1 FROM conversation_turns t WHERE t.conversation_id = c.id AND t.kind = 'user' AND t.name = '')
			AND NOT EXISTS (SELECT 1 FROM conversation_turns t WHERE t.conversation_id = c.id AND t.kind = 'assistant' AND trim(t.content, `+storage.SQLTrimSpaceChars+`) <> ?)
			AND COALESCE(r.state, 'idle') <> 'uncertain' AND COALESCE(r.outcome, '') NOT IN ('failed', 'limit_reached', 'error')
			AND (c.workspace_id IS NULL OR c.workspace_id <> ?))),
		ranked AS (SELECT *, row_number() OVER (PARTITION BY COALESCE(workspace_id = ?, 0)
			ORDER BY activity DESC, id) AS position FROM visible)
		SELECT id, created_at, title, state, outcome, activity, reply_id, seen_id, workspace_id
		FROM ranked WHERE position <= ? ORDER BY activity DESC, id`,
		noReply, noReply, backOfficeID, backOfficeID, maxConversations)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list conversations")
		return
	}
	defer rows.Close()
	type conv struct {
		ID      string `json:"id"`
		Created string `json:"created_at"`
		Updated string `json:"updated_at"`
		Title   string `json:"title"`
		State   string `json:"state"`
		Display string `json:"display"`
		Outcome string `json:"outcome"`
		Tasks   int    `json:"active_tasks"`
		// Workspace is null when the conversation is in no workspace.
		Workspace *string `json:"workspace_id"`
	}
	out := []conv{}
	for rows.Next() {
		var c conv
		var lastReply, seen int64
		if err := rows.Scan(&c.ID, &c.Created, &c.Title, &c.State, &c.Outcome, &c.Updated, &lastReply, &seen, &c.Workspace); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not list conversations")
			return
		}
		c.Title = s.redact(c.Title)
		c.Tasks = byChat[c.ID]
		switch {
		case c.State == "running":
			c.Display = "working"
		case c.State == "uncertain":
			c.Display = "needs_you"
		case c.Tasks > 0:
			c.Display = "background"
		case lastReply > seen:
			c.Display = "attention"
		default:
			c.Display = "idle"
		}
		out = append(out, c)
	}
	if rows.Err() != nil {
		s.fail(w, http.StatusInternalServerError, "could not list conversations")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"conversations": out})
}

// newConversation creates an empty conversation. An optional workspace_id in
// the body puts it in that workspace; an unknown one is a 404 and creates nothing.
func (s *Server) newConversation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if r.ContentLength != 0 && !s.readJSON(w, r, &in) {
		return
	}
	if in.WorkspaceID != "" {
		if !workspaceID.MatchString(in.WorkspaceID) {
			s.fail(w, http.StatusNotFound, "not found")
			return
		}
		if _, err := s.d.Workspaces.Get(r.Context(), in.WorkspaceID); err != nil {
			s.workspaceFailure(w, err)
			return
		}
	}
	id, err := inbox.CreateConversation(r.Context(), s.d.DB)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not create conversation")
		return
	}
	if in.WorkspaceID != "" {
		if err := s.d.Workspaces.SetConversation(r.Context(), id, in.WorkspaceID); err != nil {
			// The workspace was deleted in between: drop the empty chat rather than leave a stray one.
			_, _ = s.d.DB.ExecContext(r.Context(), `DELETE FROM conversations WHERE id = ?`, id)
			s.workspaceFailure(w, err)
			return
		}
	}
	s.json(w, http.StatusCreated, map[string]any{"id": id, "workspace_id": nilIfEmpty(in.WorkspaceID)})
}

// nilIfEmpty returns nil for empty text, so JSON shows null.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// chatProvenance is core-written metadata, never text supplied by a model.
type chatProvenance struct {
	Source string `json:"source,omitempty"`
	Origin string `json:"origin_chat_id,omitempty"`
}

// provenance reports the automated source even after the working chat is deleted.
func (s *Server) provenance(ctx context.Context, id string) (chatProvenance, error) {
	var p chatProvenance
	err := s.d.DB.QueryRowContext(ctx, `SELECT automated_source, COALESCE(origin_chat_id, '')
		FROM conversations WHERE id = ?`, id).Scan(&p.Source, &p.Origin)
	return p, err
}

// getMessages returns a page of history, the waiting messages and the state.
func (s *Server) getMessages(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	after := int64(intParam(r, "after", 0, 0, 1<<30))
	msgs, err := s.d.Loop.History(r.Context(), id, after, historyPage)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load messages")
		return
	}
	pending, err := inbox.Pending(r.Context(), s.d.DB, inbox.Conversation(id), 0, 50)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load messages")
		return
	}
	st, _ := s.d.Loop.Status(r.Context(), id)
	source, err := s.provenance(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load conversation")
		return
	}
	s.json(w, http.StatusOK, map[string]any{
		"messages": s.toMessages(r.Context(), id, msgs), "pending": s.toPending(r.Context(), pending),
		"state": st.State, "outcome": st.Outcome, "error": s.d.Hub.LastError(id), "more": len(msgs) == historyPage,
		"provenance": source,
	})
}

// postMessage queues a user message and wakes the orchestrator. It is accepted
// while the orchestrator is busy: the message is read at its next safe point,
// which is how the user interrupts or redirects a running answer.
func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	var in struct {
		Content string `json:"content"`
		// Voice says the user is in voice mode for this message.
		Voice bool `json:"voice"`
		// Attachments are IDs of files uploaded for this conversation.
		Attachments []string `json:"attachments"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	text, good := cleanText(in.Content, maxMessageBytes)
	if !good && len(in.Attachments) > 0 && strings.TrimSpace(in.Content) == "" {
		text, good = "(see attached files)", true
	}
	if !good {
		s.fail(w, http.StatusBadRequest, "write a message of up to 8192 bytes")
		return
	}
	var files []attachments.Attachment
	if len(in.Attachments) > 0 {
		if s.d.Attachments == nil {
			s.fail(w, http.StatusBadRequest, "attachments are not available")
			return
		}
		var err error
		if files, err = s.d.Attachments.Describe(r.Context(), id, in.Attachments); err != nil {
			s.fail(w, http.StatusBadRequest, "an attached file is missing, already sent or listed twice (up to 8 files)")
			return
		}
	}
	sent := text + attachments.Note(files)
	msgID, err := s.queueReply(r.Context(), id, sent, in.Attachments)
	if err != nil {
		if errors.Is(err, inbox.ErrConflict) {
			s.fail(w, http.StatusTooManyRequests, "too many unread messages; wait for the assistant to catch up")
		} else {
			s.fail(w, http.StatusInternalServerError, "could not send the message")
		}
		return
	}
	if s.d.Voice != nil {
		s.d.Voice.Modes.Set(id, in.Voice)
	}
	s.d.Hub.ClearError(id)
	s.autoTitle(r.Context(), id, text)
	if s.d.Waker != nil {
		s.d.Waker.Wake(id)
	}
	s.json(w, http.StatusAccepted, map[string]int64{"id": msgID})
}

// continueRun queues an event rather than a user reply, so retrying does
// not promote a working chat or send anything from the composer's draft.
func (s *Server) continueRun(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.d.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not continue the conversation")
		return
	}
	defer tx.Rollback()
	// Take the write lock before checking state, so two requests cannot both
	// enqueue a note or race the waker claiming the conversation.
	res, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET owner = owner
		WHERE conversation_id = ? AND state = 'idle' AND outcome IN ('failed', 'limit_reached')
		AND NOT EXISTS (SELECT 1 FROM inbox_messages WHERE conversation_id = ? AND delivered = 0)`, id, id)
	if err == nil {
		var count int64
		count, err = res.RowsAffected()
		if err == nil && count == 0 {
			s.fail(w, http.StatusConflict, "the conversation is no longer waiting to continue")
			return
		}
	}
	if err == nil {
		_, err = inbox.SendEventTx(ctx, tx, id, "The user chose to continue the current task from where the previous run stopped.")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not continue the conversation")
		return
	}
	s.d.Hub.ClearError(id)
	if s.d.Waker != nil {
		s.d.Waker.Wake(id)
	}
	w.WriteHeader(http.StatusAccepted)
}

// autoTitle asks for an automatic title when the chat has none yet.
func (s *Server) autoTitle(ctx context.Context, id, text string) {
	if s.d.AutoTitle == nil {
		return
	}
	var title string
	if err := s.d.DB.QueryRowContext(ctx, `SELECT title FROM conversations WHERE id = ?`, id).Scan(&title); err == nil && title == "" {
		s.d.AutoTitle(id, text)
	}
}

// resolve records the user's review of an uncertain operation and unlocks
// the conversation without replaying that operation.
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	note, good := cleanText(in.Note, 2000)
	if !good {
		s.fail(w, http.StatusBadRequest, "describe what you checked (up to 2000 bytes)")
		return
	}
	if err := s.d.Loop.ResolveUncertain(r.Context(), id, note); err != nil {
		s.fail(w, http.StatusConflict, "the conversation has nothing to resolve")
		return
	}
	if s.d.Waker != nil {
		s.d.Waker.Wake(id)
	}
	s.json(w, http.StatusOK, map[string]bool{"resolved": true})
}

// sse writes one Server-Sent Event and flushes it, with a fresh write deadline
// so a stalled browser cannot hold the stream open.
func sse(rc *http.ResponseController, w http.ResponseWriter, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return err
	}
	return rc.Flush()
}

// stream sends live updates for one conversation: new messages, waiting
// messages, run state, partial model text (as redacted snapshots) and errors.
// It uses plain fetch streaming on the client because EventSource cannot send
// the headers the API requires.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		s.fail(w, http.StatusTooManyRequests, "too many open streams")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if after < 0 {
		after = 0
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	events, cancel := s.d.Hub.Subscribe(id)
	defer cancel()
	var lastState, lastPending string
	var lastTitle *string
	poll := func() error {
		title, err := s.chatTitle(r.Context(), id)
		if err != nil {
			return err
		}
		if lastTitle == nil || *lastTitle != title {
			lastTitle = &title
			if err := sse(rc, w, "title", title); err != nil {
				return err
			}
		}
		for {
			msgs, err := s.d.Loop.History(r.Context(), id, after, historyPage)
			if err != nil {
				return err
			}
			if len(msgs) > 0 {
				if err := sse(rc, w, "messages", s.toMessages(r.Context(), id, msgs)); err != nil {
					return err
				}
				after = msgs[len(msgs)-1].ID
			}
			if len(msgs) < historyPage {
				break
			}
		}
		if p, err := inbox.Pending(r.Context(), s.d.DB, inbox.Conversation(id), 0, 50); err == nil {
			enc, _ := json.Marshal(s.toPending(r.Context(), p))
			if string(enc) != lastPending {
				lastPending = string(enc)
				if err := sse(rc, w, "pending", json.RawMessage(enc)); err != nil {
					return err
				}
			}
		}
		if st, err := s.d.Loop.Status(r.Context(), id); err == nil {
			cur := st.State + "/" + st.Outcome
			if cur != lastState {
				lastState = cur
				return sse(rc, w, "status", map[string]string{"state": st.State, "outcome": st.Outcome, "error": s.d.Hub.LastError(id)})
			}
		}
		return nil
	}
	if poll() != nil {
		return
	}
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	beat := time.NewTicker(heartbeatEvery)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-events:
			if sse(rc, w, ev.Name, ev) != nil {
				return
			}
		case <-tick.C:
			if poll() != nil {
				return
			}
		case <-beat.C:
			_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

// stopRun cancels the run in progress. Stopping an idle conversation is not an error.
func (s *Server) stopRun(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	// Stopping also turns autopilot off, or it would start the run again.
	if s.d.Autopilot != nil {
		_ = s.d.Autopilot.Disable(r.Context(), id, autopilot.ReasonStopped)
	}
	s.json(w, http.StatusOK, map[string]bool{"stopped": s.d.Loop.Stop(id)})
}

// renameConversation sets the title; an empty title goes back to the automatic one.
func (s *Server) renameConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title string `json:"title"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Loop.SetTitle(r.Context(), id, in.Title); err != nil {
		s.fail(w, http.StatusBadRequest, "the title must be plain text of up to 120 bytes")
		return
	}
	s.json(w, http.StatusOK, map[string]string{"title": s.redact(in.Title)})
}

// whenFree runs op, retrying briefly while a run that was just stopped winds
// down. It answers 409 if the conversation stays busy.
func (s *Server) whenFree(w http.ResponseWriter, r *http.Request, id string, op func() error) bool {
	s.d.Loop.Stop(id)
	var err error
	for i := 0; i < 30; i++ {
		if err = op(); !errors.Is(err, orchestrator.ErrBusy) {
			break
		}
		select {
		case <-r.Context().Done():
			return false
		case <-time.After(150 * time.Millisecond):
		}
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, orchestrator.ErrBusy):
		s.fail(w, http.StatusConflict, "the conversation is busy or needs review; try again in a moment")
	case errors.Is(err, orchestrator.ErrNotRewindable):
		s.fail(w, http.StatusBadRequest, "only your own messages can be edited or retried")
	case errors.Is(err, orchestrator.ErrConversationNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusInternalServerError, "could not change the conversation")
	}
	return false
}

// deleteConversation removes a conversation, stopping any run first.
func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	if s.whenFree(w, r, id, func() error { return s.d.Loop.Delete(r.Context(), id) }) {
		s.d.Hub.ClearError(id)
		w.WriteHeader(http.StatusNoContent)
	}
}

// deleteConversations starts a background job that removes many chats. The
// answer (202) describes the job; the page follows it with GET /api/deletions/{id}.
// If one chat does not exist the answer is 404 and nothing is removed. The chats
// disappear from the list at once and are removed one by one, so a crash or
// restart only delays the rest.
func (s *Server) deleteConversations(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	ids, ok := s.bulkIDs(w, in.IDs)
	if !ok {
		return
	}
	if s.d.Deletions == nil {
		s.fail(w, http.StatusServiceUnavailable, "deleting chats is not available")
		return
	}
	job, err := s.d.Deletions.Start(r.Context(), ids)
	switch {
	case err == nil:
		s.json(w, http.StatusAccepted, job)
	case errors.Is(err, deletion.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusInternalServerError, "could not delete the chats")
	}
}

// listDeletions returns the deletion jobs that still have chats to remove.
func (s *Server) listDeletions(w http.ResponseWriter, r *http.Request) {
	if s.d.Deletions == nil {
		s.json(w, http.StatusOK, map[string]any{"jobs": []deletion.Job{}})
		return
	}
	jobs, err := s.d.Deletions.Active(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the deletions")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// leftover reports how many leftover items remain: deleted chats that still
// have data stored and finished tasks that belong to no chat.
func (s *Server) leftover(w http.ResponseWriter, r *http.Request) {
	if s.d.Deletions == nil {
		s.json(w, http.StatusOK, map[string]int{"chats": 0})
		return
	}
	n, err := s.d.Deletions.CountOrphans(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not check for leftover data")
		return
	}
	s.json(w, http.StatusOK, map[string]int{"chats": n})
}

// cleanLeftover starts a job that removes all leftover items.
func (s *Server) cleanLeftover(w http.ResponseWriter, r *http.Request) {
	if s.d.Deletions == nil {
		s.fail(w, http.StatusServiceUnavailable, "deleting chats is not available")
		return
	}
	job, err := s.d.Deletions.StartOrphans(r.Context())
	switch {
	case err == nil:
		s.json(w, http.StatusAccepted, job)
	case errors.Is(err, deletion.ErrNotFound):
		s.fail(w, http.StatusNotFound, "nothing to clean up")
	default:
		s.fail(w, http.StatusInternalServerError, "could not start the clean-up")
	}
}

// getDeletion returns the progress of one deletion job.
func (s *Server) getDeletion(w http.ResponseWriter, r *http.Request) {
	s.deletionStep(w, r, s.d.Deletions.Status)
}

// cancelDeletion stops a job from removing the chats it has not reached yet.
func (s *Server) cancelDeletion(w http.ResponseWriter, r *http.Request) {
	s.deletionStep(w, r, s.d.Deletions.Cancel)
}

// deletionStep answers a request about one job with the given operation.
func (s *Server) deletionStep(w http.ResponseWriter, r *http.Request, op func(context.Context, string) (deletion.Job, error)) {
	id := r.PathValue("id")
	if s.d.Deletions == nil || !conversationID.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	job, err := op(r.Context(), id)
	switch {
	case err == nil:
		s.json(w, http.StatusOK, job)
	case errors.Is(err, deletion.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusInternalServerError, "could not read the deletion")
	}
}

// rewind drops a user message and everything after it, then (optionally) sends
// replacement text. With no text it sends the dropped message again, which is
// how retry works; with text it is edit and resend.
func (s *Server) rewind(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	var in struct {
		From    int64  `json:"from"`
		Content string `json:"content"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	text := ""
	if in.Content != "" {
		var good bool
		if text, good = cleanText(in.Content, maxMessageBytes); !good {
			s.fail(w, http.StatusBadRequest, "write a message of up to 8192 bytes")
			return
		}
	}
	var original string
	if !s.whenFree(w, r, id, func() (err error) {
		original, err = s.d.Loop.Rewind(r.Context(), id, in.From)
		return err
	}) {
		return
	}
	if text == "" {
		text = original
	}
	msgID, err := s.queueReply(r.Context(), id, text, nil)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "the earlier messages were removed but the new one could not be sent")
		return
	}
	s.d.Hub.ClearError(id)
	if s.d.Waker != nil {
		s.d.Waker.Wake(id)
	}
	s.json(w, http.StatusAccepted, map[string]int64{"id": msgID})
}
