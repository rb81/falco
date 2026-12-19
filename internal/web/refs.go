// This file serves reference cards: GET /api/refs/{type}/{id} describes one
// stored item (a message, a file, a contact) so the chat can draw it as a card
// and open it in a dialog. The cards are plain text, redacted like any other
// text the page shows. See docs/refs.md.
package web

import (
	"errors"
	"net/http"

	"falco/internal/refs"
)

// refRoutes registers the reference endpoint (behind the session gate).
func (s *Server) refRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/refs/{type}/{id}", s.getRef)
}

// getRef answers with one card. An unknown type, a bad id and a missing item
// all give the same 404, so the endpoint cannot be used to probe.
func (s *Server) getRef(w http.ResponseWriter, r *http.Request) {
	if s.d.Refs == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	c, err := s.d.Refs.Resolve(r.Context(), r.PathValue("type"), r.PathValue("id"))
	if errors.Is(err, refs.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the item")
		return
	}
	c.Name, c.Title, c.Subtitle, c.Preview, c.Body = s.redact(c.Name), s.redact(c.Title), s.redact(c.Subtitle), s.redact(c.Preview), s.redact(c.Body)
	for i := range c.Fields {
		c.Fields[i].Value = s.redact(c.Fields[i].Value)
	}
	if c.Media != nil {
		c.Media.Name = s.redact(c.Media.Name)
	}
	s.json(w, http.StatusOK, c)
}
