// This file serves the contact book: people, their contact details and the
// changes an agent has asked for. The user can do everything here. Approving
// an address, blocking it, making someone an approver and marking who "me" is
// are possible only through these endpoints, never through an agent tool.
package web

import (
	"errors"
	"net/http"

	"falco/internal/channel"
	"falco/internal/contacts"
)

// contactRoutes registers the contact book endpoints.
func (s *Server) contactRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/people", s.getPeople)
	m.HandleFunc("GET /api/people/{id}", s.getPerson)
	m.HandleFunc("POST /api/people", s.createPerson)
	m.HandleFunc("PUT /api/people/{id}", s.updatePerson)
	m.HandleFunc("DELETE /api/people/{id}", s.deletePerson)
	m.HandleFunc("POST /api/people/{id}/details", s.addDetail)
	m.HandleFunc("PUT /api/details/{id}", s.updateDetail)
	m.HandleFunc("DELETE /api/details/{id}", s.deleteDetail)
	m.HandleFunc("GET /api/details/{id}/held", s.heldMail)
	m.HandleFunc("GET /api/contact-changes", s.getContactChanges)
	m.HandleFunc("POST /api/contact-changes/{id}/approve", s.approveContactChange)
	m.HandleFunc("POST /api/contact-changes/{id}/reject", s.rejectContactChange)
}

// identifierTypes are the kinds of address the book can hold.
var identifierTypes = []string{"email", "phone", "handle", "id"}

// contactFail maps a contact book error to a reply the user can act on.
func (s *Server) contactFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contacts.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	case errors.Is(err, contacts.ErrConflict):
		s.fail(w, http.StatusConflict, "that address is already in your contacts")
	case errors.Is(err, contacts.ErrInvalid), errors.Is(err, contacts.ErrLimit):
		s.fail(w, http.StatusBadRequest, err.Error())
	default:
		s.fail(w, http.StatusInternalServerError, "could not save the contact")
	}
}

// getPeople lists people. q searches names, notes, groups, addresses and
// labels; group and status narrow the list. The list is paged: limit (default
// 200, at most 500) and offset choose the page, and "more" says whether
// another page follows.
func (s *Server) getPeople(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	st := s.d.Channel.Records().Contacts
	limit := listLimit(r)
	// One extra row tells whether another page exists.
	people, err := st.ListPeople(r.Context(), contacts.Filter{Query: q.Get("q"), Group: q.Get("group"), Status: q.Get("status"), Limit: limit + 1, Offset: intParam(r, "offset", 0, 0, 1<<20)})
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load contacts")
		return
	}
	more := len(people) > limit
	if more {
		people = people[:limit]
	}
	groups, err := st.Groups(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load contacts")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"people": people, "more": more, "groups": groups, "identifier_types": identifierTypes})
}

// getPerson reads one person with their details, for the person's own page.
func (s *Server) getPerson(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	p, err := s.d.Channel.Records().Contacts.GetPerson(r.Context(), id)
	if err != nil {
		s.contactFail(w, err)
		return
	}
	s.json(w, http.StatusOK, p)
}

// detailIn is one contact detail in a request body.
type detailIn struct {
	Type       string `json:"identifier_type"`
	Identifier string `json:"identifier"`
	Label      string `json:"label"`
}

// personIn is the body of person create and update requests; on update, only
// the fields that are present change.
type personIn struct {
	Name    *string    `json:"name"`
	Notes   *string    `json:"notes"`
	Group   *string    `json:"group"`
	IsMe    *bool      `json:"is_me"`
	Details []detailIn `json:"details"`
}

// addUserDetail checks an address and adds it as the user's own, approved
// detail of a person.
func (s *Server) addUserDetail(r *http.Request, personID int64, in detailIn) (contacts.Detail, error) {
	id, err := contacts.NormalizeIdentifier(in.Type, in.Identifier)
	if err != nil {
		return contacts.Detail{}, errors.Join(contacts.ErrInvalid, err)
	}
	return s.d.Channel.Records().Contacts.AddDetail(r.Context(), personID, contacts.DetailInput{Type: in.Type, Identifier: id, Label: in.Label, Source: contacts.SourceUser})
}

// createPerson adds a person, with optional details, all approved because the
// user is the one adding them.
func (s *Server) createPerson(w http.ResponseWriter, r *http.Request) {
	var in personIn
	if !s.readJSON(w, r, &in) {
		return
	}
	st := s.d.Channel.Records().Contacts
	var pin contacts.PersonInput
	if in.Name != nil {
		pin.Name = *in.Name
	}
	if in.Notes != nil {
		pin.Notes = *in.Notes
	}
	if in.Group != nil {
		pin.Group = *in.Group
	}
	// Check every address first so a bad one does not leave a half-made person.
	for _, d := range in.Details {
		if _, err := contacts.NormalizeIdentifier(d.Type, d.Identifier); err != nil {
			s.fail(w, http.StatusBadRequest, "that is not a valid "+d.Type+": "+d.Identifier)
			return
		}
	}
	p, err := st.CreatePerson(r.Context(), pin)
	if err != nil {
		s.contactFail(w, err)
		return
	}
	for _, d := range in.Details {
		if _, err := s.addUserDetail(r, p.ID, d); err != nil {
			_ = st.DeletePerson(r.Context(), p.ID)
			s.contactFail(w, err)
			return
		}
	}
	if in.IsMe != nil && *in.IsMe {
		_ = st.SetMe(r.Context(), p.ID, true)
	}
	got, _ := st.GetPerson(r.Context(), p.ID)
	s.json(w, http.StatusCreated, got)
}

// updatePerson changes a person's name, notes or group, or moves the "me" mark.
func (s *Server) updatePerson(w http.ResponseWriter, r *http.Request) {
	var in personIn
	id, ok := pathID(r)
	if !ok || !s.readJSON(w, r, &in) {
		return
	}
	st := s.d.Channel.Records().Contacts
	if _, err := st.UpdatePerson(r.Context(), id, contacts.PersonUpdate{Name: in.Name, Notes: in.Notes, Group: in.Group}); err != nil {
		s.contactFail(w, err)
		return
	}
	if in.IsMe != nil {
		if err := st.SetMe(r.Context(), id, *in.IsMe); err != nil {
			s.contactFail(w, err)
			return
		}
	}
	got, _ := st.GetPerson(r.Context(), id)
	s.json(w, http.StatusOK, got)
}

// deletePerson removes a person and their details. Logged messages keep their copy.
func (s *Server) deletePerson(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().Contacts.DeletePerson(r.Context(), id); err != nil {
		s.contactFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// addDetail adds an approved contact detail to a person.
func (s *Server) addDetail(w http.ResponseWriter, r *http.Request) {
	var in detailIn
	id, ok := pathID(r)
	if !ok || !s.readJSON(w, r, &in) {
		return
	}
	d, err := s.addUserDetail(r, id, in)
	if errors.Is(err, contacts.ErrInvalid) && !errors.Is(err, contacts.ErrLimit) {
		s.fail(w, http.StatusBadRequest, "that is not a valid "+in.Type)
		return
	}
	if err != nil {
		s.contactFail(w, err)
		return
	}
	s.json(w, http.StatusCreated, d)
}

// detailUpdate is the body of a detail update; present fields change.
type detailUpdate struct {
	Label      *string `json:"label"`
	Status     *string `json:"status"`
	IsApprover *bool   `json:"is_approver"`
	// ReleaseHeld, together with approving, also releases mail that waited
	// only because this sender was not approved.
	ReleaseHeld bool `json:"release_held"`
}

// updateDetail changes a detail's label, approval status or approver flag.
func (s *Server) updateDetail(w http.ResponseWriter, r *http.Request) {
	var in detailUpdate
	id, ok := pathID(r)
	if !ok || !s.readJSON(w, r, &in) {
		return
	}
	st := s.d.Channel.Records().Contacts
	d, err := st.GetDetail(r.Context(), id)
	if err != nil {
		s.contactFail(w, err)
		return
	}
	if in.Status != nil || in.IsApprover != nil {
		status, approver := d.Status, d.IsApprover
		if in.Status != nil {
			status = *in.Status
		}
		if in.IsApprover != nil {
			approver = *in.IsApprover
		}
		if err := st.SetDetail(r.Context(), id, status, approver); err != nil {
			s.contactFail(w, err)
			return
		}
	}
	if in.ReleaseHeld && in.Status != nil && *in.Status == channel.StatusApproved {
		if _, err := s.d.Channel.ReleaseFrom(r.Context(), d.IdentifierType, d.Identifier); err != nil {
			s.fail(w, http.StatusInternalServerError, "approved, but the held mail could not be released")
			return
		}
	}
	if in.Label != nil {
		if err := st.SetLabel(r.Context(), id, *in.Label); err != nil {
			s.contactFail(w, err)
			return
		}
	}
	got, _ := st.GetDetail(r.Context(), id)
	s.json(w, http.StatusOK, got)
}

// heldMail says how many received messages wait only for this address to be
// approved, so the page can offer to release them together with the approval.
func (s *Server) heldMail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	d, err := s.d.Channel.Records().Contacts.GetDetail(r.Context(), id)
	if err != nil {
		s.contactFail(w, err)
		return
	}
	held, err := s.d.Channel.HeldFrom(r.Context(), d.IdentifierType, d.Identifier)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not check held mail")
		return
	}
	s.json(w, http.StatusOK, map[string]int{"count": len(held)})
}

// deleteDetail removes one detail.
func (s *Server) deleteDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().Contacts.DeleteDetail(r.Context(), id); err != nil {
		s.contactFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getContactChanges lists the edits and deletes agents asked for, by status.
func (s *Server) getContactChanges(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Channel.Records().Contacts.ListChanges(r.Context(), r.URL.Query().Get("status"), listLimit(r))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load changes")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"changes": list})
}

// approveContactChange applies a change the agent asked for.
func (s *Server) approveContactChange(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().Contacts.Approve(r.Context(), id); err != nil {
		s.contactFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rejectContactChange discards a change the agent asked for.
func (s *Server) rejectContactChange(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Channel.Records().Contacts.Reject(r.Context(), id); err != nil {
		s.contactFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
