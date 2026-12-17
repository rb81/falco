// This file serves the autopilot switch of a chat. With autopilot on, the
// chat starts its next run by itself whenever a run only used up its limits,
// until the agent answers, the user stops it, or an optional token or time
// budget is used up. It approves nothing: the review, contact and tool
// approvals still wait for the user. See docs/autopilot.md.
package web

import (
	"math"
	"net/http"

	"falco/internal/autopilot"
)

// autopilotJSON is the state shown in the chat header.
type autopilotJSON struct {
	Enabled   bool    `json:"enabled"`
	MaxTokens int64   `json:"max_tokens"`
	MaxHours  float64 `json:"max_hours"`
	Runs      int64   `json:"runs"`
	// Reason says why autopilot turned itself off, when it did.
	Reason string `json:"reason"`
	// UsedTokens is what the chat and its workers used since autopilot was turned on.
	UsedTokens int64 `json:"used_tokens"`
}

// getAutopilot reports the autopilot state of a chat.
func (s *Server) getAutopilot(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	if s.d.Autopilot == nil {
		s.json(w, http.StatusOK, autopilotJSON{})
		return
	}
	st, err := s.d.Autopilot.Get(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read autopilot")
		return
	}
	out := autopilotJSON{Enabled: st.Enabled, MaxTokens: st.MaxTokens, MaxHours: float64(st.MaxSeconds) / 3600,
		Runs: st.Runs, Reason: st.Reason}
	if st.Enabled && s.d.Usage != nil {
		if used, err := s.d.Usage.ConversationTokens(r.Context(), id); err == nil && used > st.BaseTokens {
			out.UsedTokens = used - st.BaseTokens
		}
	}
	s.json(w, http.StatusOK, out)
}

// putAutopilot turns autopilot on or off. Budgets of zero mean no limit.
func (s *Server) putAutopilot(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	if s.d.Autopilot == nil {
		s.fail(w, http.StatusNotFound, "autopilot is not available")
		return
	}
	var in struct {
		Enabled   bool    `json:"enabled"`
		MaxTokens int64   `json:"max_tokens"`
		MaxHours  float64 `json:"max_hours"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if !in.Enabled {
		if err := s.d.Autopilot.Disable(r.Context(), id, autopilot.ReasonDisabledBy); err != nil {
			s.fail(w, http.StatusInternalServerError, "could not turn autopilot off")
			return
		}
		s.getAutopilot(w, r)
		return
	}
	if in.MaxTokens < 0 || math.IsNaN(in.MaxHours) || in.MaxHours < 0 || in.MaxHours > autopilot.MaxHours {
		s.fail(w, http.StatusBadRequest, "budgets must be zero (no limit) or positive; time is at most 720 hours")
		return
	}
	var base int64
	if s.d.Usage != nil {
		base, _ = s.d.Usage.ConversationTokens(r.Context(), id)
	}
	if err := s.d.Autopilot.Enable(r.Context(), id, in.MaxTokens, int64(in.MaxHours*3600), base); err != nil {
		s.fail(w, http.StatusBadRequest, "could not turn autopilot on")
		return
	}
	s.getAutopilot(w, r)
}
