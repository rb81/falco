// This file serves the Library API: adding, listing, searching, re-indexing,
// retagging and deleting the user's reference files. The body of an upload is
// the raw file; its name and optional workspace travel in the query. There is
// no endpoint that returns an original file. See docs/library.md.
package web

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"falco/internal/docconv"
	"falco/internal/library"
)

// libraryRoutes registers the Library endpoints (behind the session gate).
func (s *Server) libraryRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/library", s.listLibrary)
	m.HandleFunc("POST /api/library", s.addLibraryFile)
	m.HandleFunc("GET /api/library/search", s.searchLibrary)
	m.HandleFunc("PUT /api/library/{id}", s.tagLibraryFile)
	m.HandleFunc("DELETE /api/library/{id}", s.deleteLibraryFile)
	m.HandleFunc("POST /api/library/{id}/reindex", s.reindexLibraryFile)
}

// libraryFileJSON is the public description of one file (no bytes, no text).
type libraryFileJSON struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Format      string    `json:"format"`
	Size        int64     `json:"size"`
	WorkspaceID string    `json:"workspace_id"`
	Status      string    `json:"status"`
	Reason      string    `json:"reason,omitempty"`
	Units       int       `json:"units,omitempty"`
	TextBytes   int       `json:"text_bytes"`
	Truncated   bool      `json:"truncated,omitempty"`
	Chunks      int       `json:"chunks"`
	Embedded    int       `json:"embedded"`
	CreatedAt   time.Time `json:"created_at"`
}

// toLibraryJSON converts a stored file; the name is redacted like any shown text.
func (s *Server) toLibraryJSON(f library.File) libraryFileJSON {
	return libraryFileJSON{ID: f.ID, Name: s.redact(f.Name), Format: f.Format, Size: f.Size, WorkspaceID: f.Workspace,
		Status: f.Status, Reason: f.Reason, Units: f.Units, TextBytes: f.TextBytes, Truncated: f.Truncated,
		Chunks: f.Chunks, Embedded: f.Embedded, CreatedAt: f.CreatedAt}
}

// libraryFailure maps a Library error to a status and a message safe to show.
func (s *Server) libraryFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrNotFound):
		s.fail(w, http.StatusNotFound, "file not found")
	case errors.Is(err, library.ErrWorkspace):
		s.fail(w, http.StatusNotFound, "workspace not found")
	case errors.Is(err, library.ErrTooLarge):
		s.fail(w, http.StatusRequestEntityTooLarge, "the file is over 50 MiB")
	case errors.Is(err, library.ErrQuota):
		s.fail(w, http.StatusInsufficientStorage, "not enough space left in the Library; delete a file first")
	case errors.Is(err, library.ErrFull):
		s.fail(w, http.StatusConflict, "the Library holds too many files; delete some first")
	case errors.Is(err, docconv.ErrLegacy):
		s.fail(w, http.StatusUnsupportedMediaType, "old Word, Excel and PowerPoint files (.doc, .xls, .ppt) are not supported or are password protected; save a copy as docx, xlsx or pptx")
	case errors.Is(err, docconv.ErrUnsupported):
		s.fail(w, http.StatusUnsupportedMediaType, "this type of file is not supported (PDF, text, Markdown, CSV, Word, Excel, PowerPoint and OpenDocument are)")
	case errors.Is(err, library.ErrInvalid):
		s.fail(w, http.StatusBadRequest, "invalid request")
	default:
		s.fail(w, http.StatusInternalServerError, "the Library could not complete the request")
	}
}

// listLibrary returns files newest first, with usage against the quota. By
// default it lists every file; ?workspace=<id> lists only that workspace's files
// and ?workspace=global only the global ones. "files_matching" counts the
// files the filter selects, "files_total" all files held.
func (s *Server) listLibrary(w http.ResponseWriter, r *http.Request) {
	offset, limit := 0, 200
	if v := r.URL.Query().Get("offset"); v != "" {
		offset, _ = strconv.Atoi(v)
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	vis := library.Visible{All: true}
	switch ws := r.URL.Query().Get("workspace"); ws {
	case "":
	case "global":
		vis = library.Visible{Only: true}
	default:
		vis = library.Visible{Only: true, Workspace: ws}
	}
	files, err := s.d.Library.List(r.Context(), vis, offset, limit)
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	matching, err := s.d.Library.Count(r.Context(), vis)
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	usage, err := s.d.Library.Usage(r.Context())
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	out := make([]libraryFileJSON, 0, len(files))
	for _, f := range files {
		out = append(out, s.toLibraryJSON(f))
	}
	s.json(w, http.StatusOK, map[string]any{
		"files": out, "files_total": usage.Files, "files_matching": matching, "bytes": usage.Bytes, "quota": usage.Quota,
		"max_file_bytes": library.MaxFileBytes,
	})
}

// addLibraryFile stores one uploaded file. A file already held (same bytes) is
// answered with the existing one and duplicate set.
func (s *Server) addLibraryFile(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, "the file is over 50 MiB")
		} else {
			s.fail(w, http.StatusBadRequest, "the upload could not be read")
		}
		return
	}
	f, duplicate, err := s.d.Library.Add(r.Context(), r.URL.Query().Get("name"), data, r.URL.Query().Get("workspace"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	status := http.StatusCreated
	if duplicate {
		status = http.StatusOK
	}
	s.json(w, status, map[string]any{"file": s.toLibraryJSON(f), "duplicate": duplicate})
}

// searchLibrary searches all files by keyword, meaning or both. The page sees
// every file; the agent tools see only a chat's workspace plus global files.
func (s *Server) searchLibrary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, limit := 0, 10
	if v := q.Get("offset"); v != "" {
		offset, _ = strconv.Atoi(v)
	}
	if v := q.Get("limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	text := q.Get("q")
	if text == "" || len(text) > 1024 {
		s.fail(w, http.StatusBadRequest, "give 1 to 1024 bytes to search for")
		return
	}
	page, err := s.d.Library.Search(r.Context(), library.Visible{All: true}, text, offset, limit, q.Get("mode"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	for i := range page.Hits {
		page.Hits[i].Name = s.redact(page.Hits[i].Name)
		page.Hits[i].Excerpt = s.redact(page.Hits[i].Excerpt)
	}
	s.json(w, http.StatusOK, page)
}

// tagLibraryFile sets or clears a file's workspace tag. An empty
// workspace_id makes the file global.
func (s *Server) tagLibraryFile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Library.SetWorkspace(r.Context(), r.PathValue("id"), in.WorkspaceID); err != nil {
		s.libraryFailure(w, err)
		return
	}
	f, err := s.d.Library.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, s.toLibraryJSON(f))
}

// deleteLibraryFile removes a file with its text, chunks and vectors.
func (s *Server) deleteLibraryFile(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Library.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.libraryFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// reindexLibraryFile queues a file to be converted and indexed again.
func (s *Server) reindexLibraryFile(w http.ResponseWriter, r *http.Request) {
	if err := s.d.Library.Reindex(r.Context(), r.PathValue("id")); err != nil {
		s.libraryFailure(w, err)
		return
	}
	f, err := s.d.Library.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, s.toLibraryJSON(f))
}
