// This file serves the agent's stored thoughts: the show/hide setting, the
// button that deletes them all, and the lookup the chat history uses. Thoughts
// are always stored; the setting only decides whether the server returns them.
package web

import (
	"context"
	"net/http"

	"falco/internal/orchestrator"
)

// thoughtsFor returns the stored thoughts of the call and answer messages in
// the page, keyed by turn ID. It returns nothing while the setting is off, so
// hidden thoughts never leave the server. A lookup failure only hides them.
func (s *Server) thoughtsFor(ctx context.Context, conversationID string, in []orchestrator.ConversationMessage) map[int64]string {
	if on, err := orchestrator.ShowThoughts(ctx, s.d.DB); err != nil || !on {
		return nil
	}
	var ids []int64
	for _, m := range in {
		if m.Kind == "assistant" || m.Kind == "call" {
			ids = append(ids, m.ID)
		}
	}
	found, err := orchestrator.ThoughtsFor(ctx, s.d.DB, conversationID, ids)
	if err != nil {
		return nil
	}
	return found
}

// thoughtsJSON is the wire form of the setting.
type thoughtsJSON struct {
	Show bool `json:"show"`
}

// getThoughts returns whether thoughts are shown.
func (s *Server) getThoughts(w http.ResponseWriter, r *http.Request) {
	on, err := orchestrator.ShowThoughts(r.Context(), s.d.DB)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load the setting")
		return
	}
	s.json(w, http.StatusOK, thoughtsJSON{Show: on})
}

// putThoughts saves whether thoughts are shown. Storing is not affected.
func (s *Server) putThoughts(w http.ResponseWriter, r *http.Request) {
	var in thoughtsJSON
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := orchestrator.SetShowThoughts(r.Context(), s.d.DB, in.Show); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not save the setting")
		return
	}
	s.json(w, http.StatusOK, in)
}

// deleteThoughts removes every stored thought.
func (s *Server) deleteThoughts(w http.ResponseWriter, r *http.Request) {
	n, err := orchestrator.DeleteAllThoughts(r.Context(), s.d.DB)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not delete thoughts")
		return
	}
	s.json(w, http.StatusOK, map[string]int64{"deleted": n})
}
