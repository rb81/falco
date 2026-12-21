// This file serves generated images and audio (artifacts) and lists them for
// the chat and task views. Artifacts are data: they are sent with their stored
// type, never rendered as a page, and only for types on the allow-list.
// See docs/artifacts.md.
package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"falco/internal/artifacts"
)

// artifactCSP is the policy sent with an artifact. Even if a browser opened
// the file as a page, it could load and run nothing.
const artifactCSP = "default-src 'none'; sandbox"

// artifactRoutes registers the artifact endpoints (all behind the session gate).
func (s *Server) artifactRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/artifacts/{id}", s.getArtifact)
	m.HandleFunc("GET /api/conversations/{id}/artifacts", s.listConversationArtifacts)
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

// artifactFileName builds the download name of an artifact: a short ID plus
// an extension from the MIME type, so a saved audio or image opens in the right
// app. The MIME comes from the sniff allow-list, and the name is sanitized
// anyway so it can never inject header characters.
func artifactFileName(id, mime string) string {
	ext := ""
	if i := strings.IndexByte(mime, '/'); i >= 0 {
		ext = mime[i+1:]
	}
	switch strings.ToLower(ext) {
	case "mpeg":
		ext = "mp3"
	case "jpeg":
		ext = "jpg"
	default:
		var b strings.Builder
		for _, r := range strings.ToLower(ext) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			}
		}
		ext = b.String()
	}
	if ext == "" || len(ext) > 8 {
		ext = "bin"
	}
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	return "falco-" + short + "." + ext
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
	h.Set("Content-Disposition", "inline; filename=\""+artifactFileName(meta.ID, meta.MIME)+"\"")
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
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
