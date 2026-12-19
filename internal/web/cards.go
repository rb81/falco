// This file serves cards: the sandboxed frame page for one card, the list of
// cards in a conversation (which gates which chat markers are drawn), and the
// saved templates the chat agent wrote. See docs/cards.md.
package web

import (
	"errors"
	"net/http"
	"strings"

	"falco/internal/cards"
)

// cardRoutes registers the card endpoints.
func (s *Server) cardRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/conversations/{cid}/cards/{id}/frame", s.cardFrame)
	m.HandleFunc("GET /api/conversations/{id}/cards", s.listConversationCards)
	m.HandleFunc("GET /api/card-templates", s.listCardTemplates)
	m.HandleFunc("DELETE /api/card-templates/{name}", s.deleteCardTemplate)
}

// cardTokens returns the design token block of the stylesheet (everything
// before the first rule), so a card can use the same colours and sizes.
func cardTokens() string {
	css, err := staticFiles.ReadFile("static/app.css")
	if err != nil {
		return ""
	}
	head, _, _ := strings.Cut(string(css), "*, *::before")
	return head
}

// cardFrame sends one card as a complete page for the chat's iframe. The card
// must belong to the conversation in the path, so one chat's card ID does not
// open from another chat. The
// stored snapshot is filled again on every request; the response carries its
// own strict policy, which blocks scripts and all network access.
func (s *Server) cardFrame(w http.ResponseWriter, r *http.Request) {
	id, cid := r.PathValue("id"), r.PathValue("cid")
	if s.d.Cards == nil || !idPattern.MatchString(id) || !idPattern.MatchString(cid) {
		http.NotFound(w, r)
		return
	}
	c, err := s.d.Cards.Get(r.Context(), id)
	if err == nil && c.ConversationID != cid {
		err = cards.ErrNotFound
	}
	if errors.Is(err, cards.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not read the card", http.StatusInternalServerError)
		return
	}
	data, err := cards.ParseData(c.Data)
	var body string
	if err == nil {
		body, err = cards.Render(c.HTML, data)
	}
	if err != nil {
		http.Error(w, "the card could not be drawn", http.StatusUnprocessableEntity)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", cards.FrameCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cache-Control", "private, no-store")
	_, _ = w.Write([]byte(cards.Frame(cardTokens(), body)))
}

// cardJSON is the public description of one card (no template, no data).
type cardJSON struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation_id"`
	Source       string `json:"source"`
	Label        string `json:"label"`
	Height       int    `json:"height"`
	CreatedAt    string `json:"created_at"`
}

// listConversationCards lists the cards of one conversation. The chat draws a
// card marker only when its ID is in this list.
func (s *Server) listConversationCards(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.d.Cards == nil || !idPattern.MatchString(id) {
		s.json(w, http.StatusOK, map[string]any{"cards": []cardJSON{}})
		return
	}
	list, err := s.d.Cards.List(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list cards")
		return
	}
	out := make([]cardJSON, 0, len(list))
	for _, c := range list {
		out = append(out, cardJSON{ID: c.ID, Conversation: id, Source: c.Source, Label: s.redact(c.Label), Height: c.Height, CreatedAt: c.CreatedAt})
	}
	s.json(w, http.StatusOK, map[string]any{"cards": out})
}

// listCardTemplates lists the templates the chat agent saved.
func (s *Server) listCardTemplates(w http.ResponseWriter, r *http.Request) {
	if s.d.Cards == nil {
		s.json(w, http.StatusOK, map[string]any{"templates": []cards.Template{}})
		return
	}
	list, err := s.d.Cards.Templates(r.Context(), false)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list card templates")
		return
	}
	if list == nil {
		list = []cards.Template{}
	}
	s.json(w, http.StatusOK, map[string]any{"templates": list})
}

// deleteCardTemplate removes one saved template. Cards already shown keep
// their own copy and are not affected.
func (s *Server) deleteCardTemplate(w http.ResponseWriter, r *http.Request) {
	if s.d.Cards == nil {
		http.NotFound(w, r)
		return
	}
	err := s.d.Cards.DeleteTemplate(r.Context(), r.PathValue("name"))
	switch {
	case errors.Is(err, cards.ErrNotFound):
		s.fail(w, http.StatusNotFound, "no such template")
	case err != nil:
		s.fail(w, http.StatusBadRequest, "could not delete the template")
	default:
		s.json(w, http.StatusOK, map[string]any{"ok": true})
	}
}
