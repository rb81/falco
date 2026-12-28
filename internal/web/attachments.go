// This file serves chat attachments: uploading a file before a message is
// sent, showing an image back to the user, and removing a file that was not
// sent. The body of an upload is the raw file; its name travels in the query.
// Files are data: images are served with their sniffed type, never as a page.
// See docs/attachments.md.
package web

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"falco/internal/artifacts"
	"falco/internal/attachments"
)

// attachmentRoutes registers the attachment endpoints (behind the session gate).
func (s *Server) attachmentRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/conversations/{id}/attachments", s.uploadAttachment)
	m.HandleFunc("DELETE /api/conversations/{id}/attachments/{aid}", s.deleteAttachment)
	m.HandleFunc("GET /api/attachments/{id}", s.getAttachment)
	m.HandleFunc("GET /api/attachments/{id}/content", s.getAttachmentOriginal)
	m.HandleFunc("POST /api/attachments/{id}/library", s.saveAttachmentToLibrary)
}

// attachmentJSON is the public description of one attachment (no bytes).
type attachmentJSON struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Size          int    `json:"size"`
	Pages         int    `json:"pages,omitempty"`
	Provenance    string `json:"provenance"`
	TextAvailable bool   `json:"text_available"`
}

// toAttachmentJSON converts stored metadata; the name is redacted like any shown text.
func (s *Server) toAttachmentJSON(a attachments.Attachment) attachmentJSON {
	size := a.Size
	if a.Provenance == "original" {
		size = a.OriginalSize
	}
	return attachmentJSON{ID: a.ID, Name: s.redact(a.Name), Kind: string(a.Kind), Size: size, Pages: a.Pages, Provenance: a.Provenance, TextAvailable: a.TextAvailable}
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
	mimeType, kind, sniffErr := artifacts.Sniff(data)
	if sniffErr != nil || kind != artifacts.Image || mimeType != a.MIME {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	contentType := a.MIME
	disposition := "inline; filename=\"attachment-" + a.ID + "\""
	if r.URL.Query().Get("download") == "1" {
		contentType = "application/octet-stream"
		disposition = mime.FormatMediaType("attachment", map[string]string{"filename": "processed-" + a.Name})
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("Content-Disposition", disposition)
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// saveAttachmentToLibrary copies an attachment's retained original bytes into
// the Library, marked as added by the user. Nothing is preserved automatically:
// a file enters the Library only when the user asks for it here, in the chat
// view. An attachment whose original was not retained cannot be saved.
func (s *Server) saveAttachmentToLibrary(w http.ResponseWriter, r *http.Request) {
	if s.d.Attachments == nil || s.d.Library == nil {
		http.NotFound(w, r)
		return
	}
	a, data, err := s.d.Attachments.Original(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, attachments.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, attachments.ErrUnavailable):
		s.fail(w, http.StatusConflict, "this file's original is not retained, so it cannot be saved to the Library")
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, "could not read the file")
		return
	}
	up, err := s.d.Library.SaveFromChat(r.Context(), a.Name, data)
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	status := http.StatusCreated
	if up.Duplicate {
		status = http.StatusOK
	}
	s.json(w, status, map[string]any{"file": s.toLibraryJSON(up.File), "duplicate": up.Duplicate})
}

// getAttachmentOriginal serves retained bytes as a download or a sandboxed PDF preview.
func (s *Server) getAttachmentOriginal(w http.ResponseWriter, r *http.Request) {
	if s.d.Attachments == nil {
		http.NotFound(w, r)
		return
	}
	a, data, err := s.d.Attachments.Original(r.Context(), r.PathValue("id"))
	if errors.Is(err, attachments.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, attachments.ErrUnavailable) {
		http.Error(w, "original not retained", http.StatusGone)
		return
	}
	if err != nil {
		http.Error(w, "could not read the attachment", http.StatusInternalServerError)
		return
	}
	contentType, disposition := "application/octet-stream", "attachment"
	if r.URL.Query().Get("view") == "1" && a.Kind == attachments.PDF && a.MIME == "application/pdf" && bytes.HasPrefix(data, []byte("%PDF-")) {
		contentType, disposition = "application/pdf", "inline"
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Name}))
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
