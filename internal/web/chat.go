// This file serves the chat API: conversations, messages, the live event
// stream (Server-Sent Events) and recovery of a conversation that needs
// review. Everything shown to the browser is redacted first.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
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
	// maxConversations is the most conversations listed.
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
	m.HandleFunc("POST /api/conversations/{id}/resolve", s.resolve)
	m.HandleFunc("GET /api/conversations/{id}/stream", s.stream)
}

// messageJSON is one chat message. Untrusted marks worker output, which the
// UI must show as quoted data.
type messageJSON struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	Content   string `json:"content"`
	Untrusted bool   `json:"untrusted,omitempty"`
}

// pendingJSON is a message the user sent that the orchestrator has not read yet.
type pendingJSON struct {
	ID      int64  `json:"id"`
	Content string `json:"content"`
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

// toMessages converts and redacts stored messages.
func (s *Server) toMessages(in []orchestrator.ConversationMessage) []messageJSON {
	out := make([]messageJSON, 0, len(in))
	for _, m := range in {
		out = append(out, messageJSON{ID: m.ID, Kind: m.Kind, Name: m.Name, Content: s.redact(m.Content),
			Untrusted: m.Kind == "worker_completion" || m.Kind == "tool"})
	}
	return out
}

// toPending converts and redacts waiting messages.
func (s *Server) toPending(in []inbox.Message) []pendingJSON {
	out := make([]pendingJSON, 0, len(in))
	for _, m := range in {
		out = append(out, pendingJSON{ID: m.ID, Content: s.redact(m.Content)})
	}
	return out
}

// listConversations lists the newest conversations.
func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	rows, err := s.d.DB.QueryContext(r.Context(), `SELECT id, created_at FROM conversations ORDER BY created_at DESC, id LIMIT ?`, maxConversations)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list conversations")
		return
	}
	defer rows.Close()
	type conv struct {
		ID      string `json:"id"`
		Created string `json:"created_at"`
	}
	out := []conv{}
	for rows.Next() {
		var c conv
		if err := rows.Scan(&c.ID, &c.Created); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not list conversations")
			return
		}
		out = append(out, c)
	}
	if rows.Err() != nil {
		s.fail(w, http.StatusInternalServerError, "could not list conversations")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"conversations": out})
}

// newConversation creates an empty conversation.
func (s *Server) newConversation(w http.ResponseWriter, r *http.Request) {
	id, err := inbox.CreateConversation(r.Context(), s.d.DB)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not create conversation")
		return
	}
	s.json(w, http.StatusCreated, map[string]string{"id": id})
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
	s.json(w, http.StatusOK, map[string]any{
		"messages": s.toMessages(msgs), "pending": s.toPending(pending),
		"state": st.State, "outcome": st.Outcome, "error": s.d.Hub.LastError(id), "more": len(msgs) == historyPage,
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
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	text, good := cleanText(in.Content, maxMessageBytes)
	if !good {
		s.fail(w, http.StatusBadRequest, "write a message of up to 8192 bytes")
		return
	}
	msgID, err := inbox.Send(r.Context(), s.d.DB, inbox.Conversation(id), text)
	if err != nil {
		if errors.Is(err, inbox.ErrConflict) {
			s.fail(w, http.StatusTooManyRequests, "too many unread messages; wait for the assistant to catch up")
		} else {
			s.fail(w, http.StatusInternalServerError, "could not send the message")
		}
		return
	}
	s.d.Hub.ClearError(id)
	if s.d.Waker != nil {
		s.d.Waker.Wake(id)
	}
	s.json(w, http.StatusAccepted, map[string]int64{"id": msgID})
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
	poll := func() error {
		for {
			msgs, err := s.d.Loop.History(r.Context(), id, after, historyPage)
			if err != nil {
				return err
			}
			if len(msgs) > 0 {
				if err := sse(rc, w, "messages", s.toMessages(msgs)); err != nil {
					return err
				}
				after = msgs[len(msgs)-1].ID
			}
			if len(msgs) < historyPage {
				break
			}
		}
		if p, err := inbox.Pending(r.Context(), s.d.DB, inbox.Conversation(id), 0, 50); err == nil {
			enc, _ := json.Marshal(s.toPending(p))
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
