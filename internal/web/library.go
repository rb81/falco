// This file serves the Library API: adding, listing, searching, re-indexing,
// retagging and deleting the user's reference files. A file is global or
// tagged with one or more workspaces. The body of an upload is the raw file;
// its name and optional workspace travel in the query. Originals can be
// downloaded or viewed safely. See docs/library.md.
package web

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"falco/internal/artifacts"
	"falco/internal/docconv"
	"falco/internal/library"
)

// libraryRoutes registers the Library endpoints (behind the session gate).
func (s *Server) libraryRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/library", s.listLibrary)
	m.HandleFunc("POST /api/library", s.addLibraryFile)
	m.HandleFunc("GET /api/library/search", s.searchLibrary)
	m.HandleFunc("GET /api/library/{id}/content", s.getLibraryOriginal)
	m.HandleFunc("PUT /api/library/{id}", s.tagLibraryFile)
	m.HandleFunc("DELETE /api/library/{id}", s.deleteLibraryFile)
	m.HandleFunc("POST /api/library/{id}/reindex", s.reindexLibraryFile)
	m.HandleFunc("GET /api/library-deletions", s.listLibraryDeletions)
	m.HandleFunc("POST /api/library-deletions/{id}/approve", s.approveLibraryDeletion)
	m.HandleFunc("POST /api/library-deletions/{id}/reject", s.rejectLibraryDeletion)
}

// listLibraryDeletions lists the file deletions the agent asked for, by status.
// The file name is redacted like any shown name.
func (s *Server) listLibraryDeletions(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Library.ListDeleteRequests(r.Context(), r.URL.Query().Get("status"), listLimit(r))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	for i := range list {
		list[i].FileName = s.redact(list[i].FileName)
		list[i].Summary = s.redact(list[i].Summary)
	}
	s.json(w, http.StatusOK, map[string]any{"requests": list})
}

// approveLibraryDeletion deletes the file the agent asked to delete.
func (s *Server) approveLibraryDeletion(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Library.ApproveDelete(r.Context(), id); err != nil {
		s.libraryFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rejectLibraryDeletion keeps the file and closes the request.
func (s *Server) rejectLibraryDeletion(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Library.RejectDelete(r.Context(), id); err != nil {
		s.libraryFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getLibraryOriginal sends the original as a download, or safely previews text
// and PDF files when explicitly requested.
func (s *Server) getLibraryOriginal(w http.ResponseWriter, r *http.Request) {
	f, data, err := s.d.Library.Original(r.Context(), r.PathValue("id"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	contentType, disposition := "application/octet-stream", "attachment"
	if r.URL.Query().Get("view") == "1" {
		switch f.Format {
		case "pdf":
			if bytes.HasPrefix(data, []byte("%PDF-")) {
				contentType, disposition = "application/pdf", "inline"
			}
		case "text":
			contentType, disposition = "text/plain; charset=utf-8", "inline"
		default:
			// Media is shown inline only when its bytes sniff as the stored
			// type, the same check the artifact endpoint makes.
			if inlineMIME[f.Format] {
				if mime, _, serr := artifacts.Sniff(data); serr == nil && mime == f.Format {
					contentType, disposition = f.Format, "inline"
				}
			}
		}
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// libraryFileJSON is the public description of one file (no bytes, no text).
type libraryFileJSON struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
	Size   int64  `json:"size"`
	// Global is true when the file has no workspace tags; Workspaces lists the
	// tagged workspace ids otherwise.
	Global     bool      `json:"global"`
	Workspaces []string  `json:"workspaces"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	Units      int       `json:"units,omitempty"`
	TextBytes  int       `json:"text_bytes"`
	Truncated  bool      `json:"truncated,omitempty"`
	Chunks     int       `json:"chunks"`
	Embedded   int       `json:"embedded"`
	CreatedAt  time.Time `json:"created_at"`
	// Author is "user" or "agent": who added the file.
	Author string `json:"author"`
}

// toLibraryJSON converts a stored file; the name is redacted like any shown text.
func (s *Server) toLibraryJSON(f library.File) libraryFileJSON {
	return libraryFileJSON{ID: f.ID, Name: s.redact(f.Name), Format: f.Format, Size: f.Size, Global: len(f.Workspaces) == 0, Workspaces: append([]string{}, f.Workspaces...),
		Status: f.Status, Reason: f.Reason, Units: f.Units, TextBytes: f.TextBytes, Truncated: f.Truncated,
		Chunks: f.Chunks, Embedded: f.Embedded, CreatedAt: f.CreatedAt, Author: f.Author}
}

// libraryFailure maps a Library error to a status and a message safe to show.
func (s *Server) libraryFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrNotFound):
		s.fail(w, http.StatusNotFound, "file not found")
	case errors.Is(err, library.ErrLastTag):
		s.fail(w, http.StatusConflict, "that is the file's last workspace: choose whether to delete the file or make it global (when_last)")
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
// and ?workspace=global only the global ones. A file tagged with several
// workspaces is listed for each of them. "files_matching" counts the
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
// answered with the existing one and duplicate set. A requested workspace is
// added unless that file is already global; a global request makes it global.
// tags_changed says whether its tags changed. No extra space is used.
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
	up, err := s.d.Library.Upload(r.Context(), r.URL.Query().Get("name"), data, r.URL.Query().Get("workspace"))
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	status := http.StatusCreated
	if up.Duplicate {
		status = http.StatusOK
	}
	s.json(w, status, map[string]any{"file": s.toLibraryJSON(up.File), "duplicate": up.Duplicate, "tags_changed": up.TagsChanged})
}

// searchLibrary searches all files by keyword, meaning or both.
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

// tagLibraryFile changes who can use a file. The body holds exactly one of:
//   - "workspaces": [ids]  replace the tags (an empty list makes it global);
//   - "global": true       make the file global (clears all tags);
//   - "remove_workspace": id  take one tag off. If it is the file's last tag,
//     "when_last" must be "delete" or "global"; without it the answer is 409
//     and nothing changes.
//
// The answer is {"file": ..., "deleted": bool}; file is null once deleted.
func (s *Server) tagLibraryFile(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Workspaces      *[]string `json:"workspaces"`
		Global          bool      `json:"global"`
		RemoveWorkspace string    `json:"remove_workspace"`
		WhenLast        string    `json:"when_last"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	modes := 0
	for _, set := range []bool{in.Workspaces != nil, in.Global, in.RemoveWorkspace != ""} {
		if set {
			modes++
		}
	}
	if modes != 1 || (in.WhenLast != "" && in.RemoveWorkspace == "") {
		s.fail(w, http.StatusBadRequest, "give exactly one of workspaces, global or remove_workspace")
		return
	}
	id := r.PathValue("id")
	var deleted bool
	var err error
	switch {
	case in.Workspaces != nil:
		err = s.d.Library.SetWorkspaces(r.Context(), id, *in.Workspaces)
	case in.Global:
		err = s.d.Library.SetWorkspaces(r.Context(), id, nil)
	default:
		deleted, err = s.d.Library.RemoveWorkspace(r.Context(), id, in.RemoveWorkspace, library.LastTag(in.WhenLast))
	}
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	if deleted {
		s.json(w, http.StatusOK, map[string]any{"file": nil, "deleted": true})
		return
	}
	f, err := s.d.Library.Get(r.Context(), id)
	if err != nil {
		s.libraryFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"file": s.toLibraryJSON(f), "deleted": false})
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
