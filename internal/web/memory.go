// This file serves the Memory settings page: the owner's view of the agent's
// memory bank. The owner can list, search, add, edit, promote or demote,
// archive, restore and permanently delete memories, approve memories the agent
// saved after reading outside content, and set the on/off switch and the number
// of suggestions. Only the owner reaches these endpoints; plugins and workers
// never do, and workers never see memories. See docs/memory.md.
package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"falco/internal/memory"
)

// memoryRoutes registers the memory endpoints.
func (s *Server) memoryRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/memory", s.listMemory)
	m.HandleFunc("POST /api/memory", s.addMemory)
	m.HandleFunc("PUT /api/memory/settings", s.putMemorySettings)
	m.HandleFunc("PUT /api/memory/{id}", s.editMemory)
	m.HandleFunc("PUT /api/memory/{id}/weight", s.weighMemory)
	m.HandleFunc("POST /api/memory/{id}/{action}", s.moveMemory)
	m.HandleFunc("GET /api/memory/{id}/versions", s.memoryVersions)
	m.HandleFunc("DELETE /api/memory/{id}", s.forgetMemory)
}

// memoryJSON is one memory as the page shows it.
type memoryJSON struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Event        string `json:"event"`
	Description  string `json:"description"`
	WhenToRecall string `json:"when_to_recall"`
	ExpiresAt    string `json:"expires_at"`
	Weight       int    `json:"weight"`
	Origin       string `json:"origin"`
	External     bool   `json:"external"`
	Status       string `json:"status"`
	Source       string `json:"source"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	ArchivedAt   string `json:"archived_at"`
}

// memoryOf converts a memory. Text is shown as stored: the owner may need to
// see exactly what the agent kept, and it goes into the page as plain text.
func memoryOf(m memory.Memory) memoryJSON {
	j := memoryJSON{ID: m.ID, Title: m.Title, Event: m.Event, Description: m.Description, WhenToRecall: m.RecallWhen, Weight: m.Weight,
		Origin: m.Origin, External: m.External, Status: m.Status, Source: m.Source,
		CreatedAt: m.CreatedAt.Format(time.RFC3339), UpdatedAt: m.UpdatedAt.Format(time.RFC3339)}
	if m.ExpiresAt != nil {
		j.ExpiresAt = m.ExpiresAt.Format(time.RFC3339)
	}
	if m.ArchivedAt != nil {
		j.ArchivedAt = m.ArchivedAt.Format(time.RFC3339)
	}
	return j
}

// memoryInput is the body of an add or edit.
type memoryInput struct {
	Title        string `json:"title"`
	Event        string `json:"event"`
	Description  string `json:"description"`
	WhenToRecall string `json:"when_to_recall"`
	// Expires is "forever", a length such as "30 days", or a date. On an edit,
	// "keep" leaves the expiry exactly as it is.
	Expires string `json:"expires"`
}

// toInput converts a request body, parsing the expiry wording.
func (b memoryInput) toInput() (memory.Input, error) {
	exp, err := memory.ParseExpiry(b.Expires, time.Now())
	if err != nil {
		return memory.Input{}, fmt.Errorf("%w: %s", memory.ErrInvalid, err)
	}
	return memory.Input{Title: b.Title, Event: b.Event, Description: b.Description, RecallWhen: b.WhenToRecall, ExpiresAt: exp}, nil
}

// memoryFail maps a memory error to a reply. Messages from ErrInvalid are
// written for people, so they are shown; anything else is not.
func (s *Server) memoryFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		s.fail(w, http.StatusNotFound, "no such memory")
	case errors.Is(err, memory.ErrInvalid), errors.Is(err, memory.ErrFull):
		s.fail(w, http.StatusBadRequest, err.Error())
	default:
		s.fail(w, http.StatusInternalServerError, "the memory bank could not complete that")
	}
}

// memoryID reads the memory id from the path.
func (s *Server) memoryID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.fail(w, http.StatusNotFound, "no such memory")
		return 0, false
	}
	return id, true
}

// memoryReady refuses when no bank is wired in.
func (s *Server) memoryReady(w http.ResponseWriter) bool {
	if s.d.Memory == nil {
		s.fail(w, http.StatusNotFound, "the memory bank is not available")
		return false
	}
	return true
}

// listMemory returns a page of memories, the counts per status and the settings.
func (s *Server) listMemory(w http.ResponseWriter, r *http.Request) {
	if !s.memoryReady(w) {
		return
	}
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	list, more, err := s.d.Memory.List(r.Context(), memory.Filter{Status: q.Get("status"), Query: q.Get("q"), Offset: offset, Limit: 25})
	if err != nil {
		s.memoryFail(w, err)
		return
	}
	counts, err := s.d.Memory.Counts(r.Context())
	if err != nil {
		s.memoryFail(w, err)
		return
	}
	st, err := s.d.Memory.Settings(r.Context())
	if err != nil {
		s.memoryFail(w, err)
		return
	}
	out := make([]memoryJSON, len(list))
	for i, m := range list {
		out[i] = memoryOf(m)
	}
	s.json(w, http.StatusOK, map[string]any{"memories": out, "more": more, "counts": counts,
		"enabled": st.Enabled, "suggestions": st.Suggestions, "max": memory.MaxMemories, "grace_days": int(memory.ArchiveGrace / (24 * time.Hour))})
}

// addMemory saves a memory the owner wrote. It is active at once.
func (s *Server) addMemory(w http.ResponseWriter, r *http.Request) {
	if !s.memoryReady(w) {
		return
	}
	var body memoryInput
	if !s.readJSON(w, r, &body) {
		return
	}
	in, err := body.toInput()
	in.Source = "Memory page"
	if err == nil {
		var m memory.Memory
		if m, err = s.d.Memory.Add(r.Context(), in, memory.Owner, memory.Active); err == nil {
			s.json(w, http.StatusCreated, memoryOf(m))
			return
		}
	}
	s.memoryFail(w, err)
}

// editMemory changes a memory's wording or expiry. The old wording is kept as a version.
func (s *Server) editMemory(w http.ResponseWriter, r *http.Request) {
	id, ok := s.memoryID(w, r)
	if !ok || !s.memoryReady(w) {
		return
	}
	var body memoryInput
	if !s.readJSON(w, r, &body) {
		return
	}
	keepExpiry := strings.TrimSpace(body.Expires) == "keep"
	if keepExpiry {
		body.Expires = ""
	}
	in, err := body.toInput()
	if err == nil && keepExpiry {
		var old memory.Memory
		if old, err = s.d.Memory.Get(r.Context(), id); err == nil {
			in.ExpiresAt = old.ExpiresAt
		}
	}
	if err == nil {
		var m memory.Memory
		if m, err = s.d.Memory.Update(r.Context(), id, in, false); err == nil {
			s.json(w, http.StatusOK, memoryOf(m))
			return
		}
	}
	s.memoryFail(w, err)
}

// weighMemory promotes or demotes a memory.
func (s *Server) weighMemory(w http.ResponseWriter, r *http.Request) {
	id, ok := s.memoryID(w, r)
	if !ok || !s.memoryReady(w) {
		return
	}
	var body struct {
		Weight int `json:"weight"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if err := s.d.Memory.SetWeight(r.Context(), id, body.Weight); err != nil {
		s.memoryFail(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]int{"weight": body.Weight})
}

// moveMemory approves, archives or restores a memory.
func (s *Server) moveMemory(w http.ResponseWriter, r *http.Request) {
	id, ok := s.memoryID(w, r)
	if !ok || !s.memoryReady(w) {
		return
	}
	var m memory.Memory
	var err error
	switch r.PathValue("action") {
	case "approve":
		m, err = s.d.Memory.Approve(r.Context(), id)
	case "archive":
		m, err = s.d.Memory.Archive(r.Context(), id)
	case "restore":
		m, err = s.d.Memory.Restore(r.Context(), id)
	default:
		s.fail(w, http.StatusNotFound, "no such action")
		return
	}
	if err != nil {
		s.memoryFail(w, err)
		return
	}
	s.json(w, http.StatusOK, memoryOf(m))
}

// memoryVersions lists the older wordings of a memory.
func (s *Server) memoryVersions(w http.ResponseWriter, r *http.Request) {
	id, ok := s.memoryID(w, r)
	if !ok || !s.memoryReady(w) {
		return
	}
	if _, err := s.d.Memory.Get(r.Context(), id); err != nil {
		s.memoryFail(w, err)
		return
	}
	old, at, err := s.d.Memory.Versions(r.Context(), id)
	if err != nil {
		s.memoryFail(w, err)
		return
	}
	out := make([]map[string]string, len(old))
	for i, v := range old {
		out[i] = map[string]string{"title": v.Title, "event": v.Event, "description": v.Description, "when_to_recall": v.RecallWhen, "changed_at": at[i].Format(time.RFC3339)}
	}
	s.json(w, http.StatusOK, map[string]any{"versions": out})
}

// forgetMemory deletes a memory for good, with its versions and search entries.
func (s *Server) forgetMemory(w http.ResponseWriter, r *http.Request) {
	id, ok := s.memoryID(w, r)
	if !ok || !s.memoryReady(w) {
		return
	}
	if err := s.d.Memory.Forget(r.Context(), id); err != nil {
		s.memoryFail(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"deleted": true})
}

// putMemorySettings saves the on/off switch and the number of suggestions.
func (s *Server) putMemorySettings(w http.ResponseWriter, r *http.Request) {
	if !s.memoryReady(w) {
		return
	}
	var body struct {
		Enabled     bool `json:"enabled"`
		Suggestions int  `json:"suggestions"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if err := s.d.Memory.SetSettings(r.Context(), memory.Settings{Enabled: body.Enabled, Suggestions: body.Suggestions}); err != nil {
		s.memoryFail(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"enabled": body.Enabled, "suggestions": body.Suggestions})
}
