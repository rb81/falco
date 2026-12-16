// This file serves chat attachments: uploading a file before a message is
// sent, showing an image back to the user, and removing a file that was not
// sent. The body of an upload is the raw file; its name travels in the query.
// Files are data: images are served with their sniffed type, never as a page.
// See docs/attachments.md.
package web

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"falco/internal/attachments"
)

// attachmentRoutes registers the attachment endpoints (behind the session gate).
func (s *Server) attachmentRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/conversations/{id}/attachments", s.uploadAttachment)
	m.HandleFunc("DELETE /api/conversations/{id}/attachments/{aid}", s.deleteAttachment)
	m.HandleFunc("GET /api/attachments/{id}", s.getAttachment)
}

// attachmentJSON is the public description of one attachment (no bytes).
type attachmentJSON struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Size  int    `json:"size"`
	Pages int    `json:"pages,omitempty"`
}

// toAttachmentJSON converts stored metadata; the name is redacted like any shown text.
func (s *Server) toAttachmentJSON(a attachments.Attachment) attachmentJSON {
	return attachmentJSON{ID: a.ID, Name: s.redact(a.Name), Kind: string(a.Kind), Size: a.Size, Pages: a.Pages}
}

// uploadAttachment stores one file for a conversation and answers with its description.
func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok || s.d.Attachments == nil {
		if ok {
			s.fail(w, http.StatusNotFound, "attachments are not available")
		}
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, "the file is over 20 MiB")
		} else {
			s.fail(w, http.StatusBadRequest, "the upload could not be read")
		}
		return
	}
	a, err := s.d.Attachments.Add(r.Context(), id, r.URL.Query().Get("name"), data)
	switch {
	case errors.Is(err, attachments.ErrTooLarge):
		s.fail(w, http.StatusRequestEntityTooLarge, "the file is empty or over 20 MiB")
	case errors.Is(err, attachments.ErrNotAllowed), errors.Is(err, attachments.ErrNoText), errors.Is(err, attachments.ErrBadPDF):
		s.fail(w, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		s.fail(w, http.StatusInternalServerError, "could not store the file")
	default:
		s.json(w, http.StatusCreated, s.toAttachmentJSON(a))
	}
}

// deleteAttachment removes a file that was uploaded but not sent.
func (s *Server) deleteAttachment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok || s.d.Attachments == nil {
		return
	}
	if err := s.d.Attachments.Remove(r.Context(), id, r.PathValue("aid")); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getAttachment sends an image back for display. A PDF, an unknown ID or a
// malformed ID is a plain 404, since only images are shown inline.
func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request) {
	if s.d.Attachments == nil {
		http.NotFound(w, r)
		return
	}
	a, data, err := s.d.Attachments.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, attachments.ErrNotFound) || (err == nil && (a.Kind != attachments.Image || !inlineMIME[a.MIME])) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not read the attachment", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.MIME)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("Content-Disposition", "inline; filename=\"attachment-"+a.ID+"\"")
	h.Set("Cache-Control", "private, max-age=3600, immutable")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
