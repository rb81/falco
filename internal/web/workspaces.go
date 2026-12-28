// This file serves the workspaces API: named groups of conversations, each
// with its own instructions for the chat agent, and moving a conversation
// into or out of a workspace. A workspace never owns a conversation's
// existence: deleting one keeps its chats.
package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"falco/internal/library"
	"falco/internal/workspaces"
)

// workspaceID matches the 32-hex identifiers the store creates.
var workspaceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// workspaceRoutes registers the workspace endpoints.
func (s *Server) workspaceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/workspaces", s.listWorkspaces)
	m.HandleFunc("POST /api/workspaces", s.createWorkspace)
	m.HandleFunc("GET /api/workspaces/{id}", s.getWorkspace)
	m.HandleFunc("PUT /api/workspaces/{id}", s.updateWorkspace)
	m.HandleFunc("DELETE /api/workspaces/{id}", s.deleteWorkspace)
	m.HandleFunc("PUT /api/conversations/{id}/workspace", s.setConversationWorkspace)
	m.HandleFunc("POST /api/conversations/bulk/move", s.moveConversations)
	m.HandleFunc("GET /api/workspaces/{id}/library-context", s.workspaceLibraryContext)
	m.HandleFunc("PUT /api/workspaces/{id}/library-context/{fileID}", s.setWorkspaceLibraryContextMode)
}

// workspaceLibraryFailure maps a context-mode store error to an HTTP response.
func (s *Server) workspaceLibraryFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrWorkspace), errors.Is(err, library.ErrNotFound):
		s.fail(w, http.StatusNotFound, "workspace or linked file not found")
	case errors.Is(err, library.ErrInvalid):
		s.fail(w, http.StatusBadRequest, "mode must be reference or full_text")
	case errors.Is(err, library.ErrContextMedia):
		s.fail(w, http.StatusBadRequest, "images and audio have no text to include, so this file can only be linked as a reference")
	default:
		s.fail(w, http.StatusInternalServerError, "could not read or save workspace Library context")
	}
}

// workspaceLibraryContext lists this workspace's Library links and saved modes.
func (s *Server) workspaceLibraryContext(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspaceFromPath(w, r)
	if !ok {
		return
	}
	if s.d.Library == nil {
		s.fail(w, http.StatusServiceUnavailable, "Library is unavailable")
		return
	}
	files, err := s.d.Library.WorkspaceFiles(r.Context(), ws.ID)
	if err != nil {
		s.workspaceLibraryFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"files": files})
}

// setWorkspaceLibraryContextMode changes the mode of one linked Library file.
func (s *Server) setWorkspaceLibraryContextMode(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspaceFromPath(w, r)
	if !ok {
		return
	}
	fileID := r.PathValue("fileID")
	if !workspaceID.MatchString(fileID) {
		s.fail(w, http.StatusNotFound, "workspace or linked file not found")
		return
	}
	if s.d.Library == nil {
		s.fail(w, http.StatusServiceUnavailable, "Library is unavailable")
		return
	}
	var in struct {
		Mode library.ContextMode `json:"mode"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Library.SetWorkspaceFileMode(r.Context(), ws.ID, fileID, in.Mode); err != nil {
		s.workspaceLibraryFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"file_id": fileID, "mode": in.Mode})
}

// workspaceJSON is the wire form of a workspace. The list leaves the
// instructions out (it reports their size) so it stays small.
type workspaceJSON struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Instructions *string `json:"instructions,omitempty"`
	Bytes        int     `json:"instructions_bytes"`
	// LibraryFiles is how many library files are tagged with the workspace; it is
	// set when one workspace is read, so the delete dialog can ask what to do.
	LibraryFiles *int   `json:"library_files,omitempty"`
	Created      string `json:"created_at"`
	Updated      string `json:"updated_at"`
	// System marks the workspace Falco itself owns (the Back Office): the
	// user cannot rename, edit or delete it, and chats cannot be moved into
	// it or out of it by hand.
	System bool `json:"system,omitempty"`
	// Hidden is the user's choice to keep the workspace out of the chat list.
	Hidden bool `json:"hidden,omitempty"`
}

// toWorkspace converts a stored workspace; withText includes its instructions.
func toWorkspace(w workspaces.Workspace, withText bool) workspaceJSON {
	out := workspaceJSON{ID: w.ID, Name: w.Name, Bytes: len(w.Instructions), Created: w.CreatedAt, Updated: w.UpdatedAt,
		System: w.System, Hidden: w.Hidden}
	if withText {
		out.Instructions = &w.Instructions
	}
	return out
}

// workspaceFailure turns a store error into the matching reply.
func (s *Server) workspaceFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspaces.ErrNotFound), errors.Is(err, workspaces.ErrConversationNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	case errors.Is(err, workspaces.ErrInvalid):
		s.fail(w, http.StatusBadRequest, "the name must be one line of up to 80 bytes, and the instructions up to 16384 bytes of text")
	case errors.Is(err, workspaces.ErrExists):
		s.fail(w, http.StatusConflict, "a workspace with that name already exists")
	case errors.Is(err, workspaces.ErrLibraryChoice):
		s.fail(w, http.StatusConflict, "this workspace has library files; choose to delete them or keep them as global files")
	case errors.Is(err, workspaces.ErrLimit):
		s.fail(w, http.StatusConflict, "too many workspaces; delete one first")
	case errors.Is(err, workspaces.ErrSystem):
		s.fail(w, http.StatusForbidden, "this workspace is owned by Falco: it cannot be renamed, edited or deleted, and chats cannot be moved into or out of it by hand")
	default:
		s.fail(w, http.StatusInternalServerError, "could not save the workspace")
	}
}

// workspaceFromPath validates the path id and loads the workspace.
func (s *Server) workspaceFromPath(w http.ResponseWriter, r *http.Request) (workspaces.Workspace, bool) {
	id := r.PathValue("id")
	if !workspaceID.MatchString(id) {
		s.fail(w, http.StatusNotFound, "not found")
		return workspaces.Workspace{}, false
	}
	ws, err := s.d.Workspaces.Get(r.Context(), id)
	if err != nil {
		s.workspaceFailure(w, err)
		return workspaces.Workspace{}, false
	}
	return ws, true
}

// listWorkspaces returns every workspace ordered by name.
func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Workspaces.List(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not list workspaces")
		return
	}
	out := make([]workspaceJSON, 0, len(list))
	for _, ws := range list {
		out = append(out, toWorkspace(ws, false))
	}
	s.json(w, http.StatusOK, map[string]any{"workspaces": out})
}

// getWorkspace returns one workspace with its instructions.
func (s *Server) getWorkspace(w http.ResponseWriter, r *http.Request) {
	if ws, ok := s.workspaceFromPath(w, r); ok {
		out := toWorkspace(ws, true)
		n, err := s.d.Workspaces.LibraryFiles(r.Context(), ws.ID)
		if err != nil {
			s.workspaceFailure(w, err)
			return
		}
		out.LibraryFiles = &n
		s.json(w, http.StatusOK, out)
	}
}

// createWorkspace adds a workspace.
func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string `json:"name"`
		Instructions string `json:"instructions"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	ws, err := s.d.Workspaces.Create(r.Context(), in.Name, in.Instructions)
	if err != nil {
		s.workspaceFailure(w, err)
		return
	}
	s.json(w, http.StatusCreated, toWorkspace(ws, true))
}

// updateWorkspace renames a workspace and/or replaces its instructions. A
// field left out stays as it is; instructions may be set to empty text.
func (s *Server) updateWorkspace(w http.ResponseWriter, r *http.Request) {
	current, ok := s.workspaceFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Name         *string `json:"name"`
		Instructions *string `json:"instructions"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Name == nil && in.Instructions == nil {
		s.fail(w, http.StatusBadRequest, "send a name, instructions, or both")
		return
	}
	if in.Name != nil {
		current.Name = *in.Name
	}
	if in.Instructions != nil {
		current.Instructions = *in.Instructions
	}
	ws, err := s.d.Workspaces.Update(r.Context(), current.ID, current.Name, current.Instructions)
	if err != nil {
		s.workspaceFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, toWorkspace(ws, true))
}

// deleteWorkspace removes a workspace but keeps its chats and Library files.
func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.workspaceFromPath(w, r)
	if !ok {
		return
	}
	choice := workspaces.LibraryChoice(r.URL.Query().Get("library"))
	if choice != workspaces.LibraryUnset && choice != workspaces.LibraryPromote {
		s.fail(w, http.StatusBadRequest, "workspace deletion keeps Library files")
		return
	}
	if err := s.d.Workspaces.Delete(r.Context(), ws.ID, choice); err != nil {
		s.workspaceFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setConversationWorkspace moves a conversation into a workspace. The body
// must hold workspace_id; null or an empty string moves it out of any workspace.
// The store refuses both directions for a system-owned workspace (403): a user
// message in a Back Office chat is the only way out of it.
func (s *Server) setConversationWorkspace(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	var in struct {
		WorkspaceID json.RawMessage `json:"workspace_id"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	target := ""
	switch {
	case in.WorkspaceID == nil:
		s.fail(w, http.StatusBadRequest, "send workspace_id (null for no workspace)")
		return
	case string(in.WorkspaceID) != "null":
		if json.Unmarshal(in.WorkspaceID, &target) != nil {
			s.fail(w, http.StatusBadRequest, "workspace_id must be text or null")
			return
		}
	}
	if target != "" && !workspaceID.MatchString(target) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Workspaces.SetConversation(r.Context(), id, target); err != nil {
		s.workspaceFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"workspace_id": nilIfEmpty(target)})
}

// maxBulkConversations bounds how many chats one bulk request may name.
const maxBulkConversations = 200

// bulkIDs reads and checks the "ids" of a bulk request: between 1 and
// maxBulkConversations well-formed chat ids. Repeats are dropped, order kept.
// It answers the request itself and returns false when the list is not usable.
func (s *Server) bulkIDs(w http.ResponseWriter, ids []string) ([]string, bool) {
	if len(ids) == 0 || len(ids) > maxBulkConversations {
		s.fail(w, http.StatusBadRequest, "choose between 1 and 200 chats")
		return nil, false
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !conversationID.MatchString(id) {
			s.fail(w, http.StatusBadRequest, "one of the chat ids is not valid")
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, true
}

// moveConversations moves many chats into a workspace, or out of any workspace
// when workspace_id is null or empty, all or nothing: if the workspace or any
// chat does not exist, no chat is moved. A batch that names a chat of a
// system-owned workspace is refused whole (403), as the single move is.
func (s *Server) moveConversations(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs         []string        `json:"ids"`
		WorkspaceID json.RawMessage `json:"workspace_id"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	ids, ok := s.bulkIDs(w, in.IDs)
	if !ok {
		return
	}
	target := ""
	switch {
	case in.WorkspaceID == nil:
		s.fail(w, http.StatusBadRequest, "send workspace_id (null for no workspace)")
		return
	case string(in.WorkspaceID) != "null":
		if json.Unmarshal(in.WorkspaceID, &target) != nil {
			s.fail(w, http.StatusBadRequest, "workspace_id must be text or null")
			return
		}
	}
	if target != "" && !workspaceID.MatchString(target) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Workspaces.SetConversations(r.Context(), ids, target); err != nil {
		s.workspaceFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"moved": len(ids), "workspace_id": nilIfEmpty(target)})
}

// backOfficeJSON is the wire form of the Back Office visibility setting.
type backOfficeJSON struct {
	Show bool `json:"show"`
}

// systemWorkspace loads the system-owned Back Office workspace, answering the
// request itself and returning false when it cannot.
func (s *Server) systemWorkspace(w http.ResponseWriter, r *http.Request) (workspaces.Workspace, bool) {
	if s.d.Workspaces == nil {
		s.fail(w, http.StatusServiceUnavailable, "workspaces are not available")
		return workspaces.Workspace{}, false
	}
	bo, err := s.d.Workspaces.System(r.Context())
	if errors.Is(err, workspaces.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not found")
		return workspaces.Workspace{}, false
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load the Back Office workspace")
		return workspaces.Workspace{}, false
	}
	return bo, true
}

// getBackOffice returns whether the Back Office workspace is shown in the
// chat list. It is shown unless the user hid it.
func (s *Server) getBackOffice(w http.ResponseWriter, r *http.Request) {
	bo, ok := s.systemWorkspace(w, r)
	if !ok {
		return
	}
	s.json(w, http.StatusOK, backOfficeJSON{Show: !bo.Hidden})
}

// putBackOffice saves whether the Back Office workspace is shown in the chat
// list. Hiding it changes only the listing: its chats keep running.
func (s *Server) putBackOffice(w http.ResponseWriter, r *http.Request) {
	bo, ok := s.systemWorkspace(w, r)
	if !ok {
		return
	}
	var in backOfficeJSON
	if !s.readJSON(w, r, &in) {
		return
	}
	if err := s.d.Workspaces.SetHidden(r.Context(), bo.ID, !in.Show); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not save the setting")
		return
	}
	s.json(w, http.StatusOK, in)
}
