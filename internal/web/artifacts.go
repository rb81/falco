// This file serves generated images and audio (artifacts) and lists them for
// the chat and task views. Artifacts are data: they are sent with their stored
// type, never rendered as a page, and only for types on the allow-list.
// See docs/artifacts.md.
package web

import (
	"errors"
	"net/http"
	"strconv"

	"falco/internal/artifacts"
)

// artifactCSP is the policy sent with an artifact. Even if a browser opened
// the file as a page, it could load and run nothing.
const artifactCSP = "default-src 'none'; sandbox"

// artifactRoutes registers the artifact endpoints (all behind the session gate).
func (s *Server) artifactRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/artifacts/{id}", s.getArtifact)
	m.HandleFunc("GET /api/conversations/{id}/artifacts", s.listConversationArtifacts)
	m.HandleFunc("POST /api/artifacts/{id}/library", s.saveArtifactToLibrary)
}

// artifactJSON is the public description of one artifact (no bytes).
type artifactJSON struct {
	ID        string `json:"id"`
	WorkerID  string `json:"worker_id"`
	Kind      string `json:"kind"`
	MIME      string `json:"mime"`
	Size      int    `json:"size"`
	Alt       string `json:"alt"`
	CreatedAt string `json:"created_at"`
}

// toArtifactJSON converts stored metadata, redacting known secrets from the description.
func (s *Server) toArtifactJSON(m artifacts.Meta) artifactJSON {
	return artifactJSON{ID: m.ID, WorkerID: m.WorkerID, Kind: string(m.Kind), MIME: m.MIME, Size: m.Size, Alt: s.redact(m.Alt), CreatedAt: m.CreatedAt}
}

// inlineMIME lists the types that may be shown in the page. Stored rows can
// only hold these (the database enforces it), and the check is repeated here
// so a future change to the list cannot silently make a type inline.
var inlineMIME = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true,
	"audio/mpeg": true, "audio/wav": true, "audio/ogg": true, "audio/flac": true, "audio/aac": true, "audio/mp4": true,
}

// getArtifact sends one artifact's bytes. An unknown, malformed or
// unlisted-type artifact is a plain 404.
func (s *Server) getArtifact(w http.ResponseWriter, r *http.Request) {
	if s.d.Artifacts == nil {
		http.NotFound(w, r)
		return
	}
	meta, data, err := s.d.Artifacts.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, artifacts.ErrNotFound) || (err == nil && !inlineMIME[meta.MIME]) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not read the artifact", http.StatusInternalServerError)
		return
	}
	mimeType, kind, sniffErr := artifacts.Sniff(data)
	if sniffErr != nil || mimeType != meta.MIME || kind != meta.Kind {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", meta.MIME)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	// Inline, so the page can play or show the file; the name still carries an
	// extension because some browsers save the header's name over the link's
	// download attribute.
	h.Set("Content-Disposition", "inline; filename=\""+artifacts.FileName(meta.ID, meta.MIME)+"\"")
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// saveArtifactToLibrary copies a generated image or audio file into the
// Library, marked as added by the user, when the user asks for it in the chat
// view. Nothing is preserved automatically: media shown in a chat dies with
// the chat unless the user saves it here or the agent saves it with its tool.
func (s *Server) saveArtifactToLibrary(w http.ResponseWriter, r *http.Request) {
	if s.d.Artifacts == nil || s.d.Library == nil {
		http.NotFound(w, r)
		return
	}
	meta, data, err := s.d.Artifacts.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, artifacts.ErrNotFound) || (err == nil && !inlineMIME[meta.MIME]) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not read the artifact", http.StatusInternalServerError)
		return
	}
	name := meta.Alt
	if name == "" {
		name = artifacts.FileName(meta.ID, meta.MIME)
	}
	up, err := s.d.Library.SaveFromChat(r.Context(), name, data)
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

// listConversationArtifacts lists the artifacts made by workers that were
// started from a conversation. The chat view shows a media marker in a reply
// only when its ID is in this list.
func (s *Server) listConversationArtifacts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.d.Artifacts == nil || !idPattern.MatchString(id) {
		s.json(w, http.StatusOK, map[string]any{"artifacts": []artifactJSON{}})
		return
	}
	list, err := s.d.Artifacts.ForConversation(r.Context(), id)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list artifacts")
		return
	}
	out := make([]artifactJSON, 0, len(list))
	for _, m := range list {
		out = append(out, s.toArtifactJSON(m))
	}
	s.json(w, http.StatusOK, map[string]any{"artifacts": out})
}
