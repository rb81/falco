// This file serves owner file operations through an injected, bounded adapter.
package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"falco/internal/files"
	"falco/internal/pluginmeta"
)

const ownerTransferLimit = 50 << 20

// Owner file errors are safe categories; underlying backend errors are not sent to browsers.
var (
	ErrOwnerUnsupported = errors.New("owner files unsupported")
	ErrOwnerNotFound    = errors.New("owner file not found")
	ErrOwnerConflict    = errors.New("owner file conflict")
	ErrOwnerQuota       = errors.New("owner file quota exceeded")
	ErrOwnerTooLarge    = errors.New("owner file exceeds transfer limit")
	ErrOwnerDenied      = errors.New("owner file access denied")
	ErrOwnerUnavailable = errors.New("owner files temporarily unavailable")
	ErrOwnerInvalid     = errors.New("invalid owner file request")
	ErrOwnerUncertain   = errors.New("owner file outcome uncertain")
)

// OwnerFiles is the host-owned files adapter used only by authenticated owners.
// Implementations must recheck the instance, its approval, access level and
// reference scope and any required endpoint grant at execution/commit time,
// enforce the byte cap before
// allocating a download, and never return host paths or secret material.
// Retained must expose only detached roots. Recover must atomically attach only
// a retained root to an enabled, approved, empty compatible account. Cleanup
// must atomically exclude recovery and active roots, durably queue bounded
// cleanup and preserve failed jobs. Calls must honor context cancellation.
type OwnerFiles interface {
	Browse(context.Context, string, string, string, int) (OwnerFilePage, error)
	Upload(context.Context, string, string, string, []byte) (OwnerFile, error)
	Download(context.Context, string, string) (OwnerDownload, error)
	Retained(context.Context, string, int) (OwnerRetainedPage, error)
	Recover(context.Context, string, string) error
	Cleanup(context.Context, string) error
}

// OwnerFileCapabilities reports whether a file account can use owner-only transfer features.
type OwnerFileCapabilities interface {
	OwnerUploadAvailable(context.Context, string) bool
}

// OwnerFileMutations changes only files identified by instance-bound opaque IDs.
// Backends must bind each source ID to the file version at issuance and
// reject stale or unversioned IDs rather than operating on changed content.
// They must recheck account state, access, reference scope and any endpoint
// grant at execution and commit, prevent overwrites, and invalidate stale IDs.
// An empty destination selects the account root; an empty name preserves the
// original name. Calls must honor cancellation and report uncertain outcomes.
type OwnerFileMutations interface {
	Move(context.Context, string, string, string, string) error
	Delete(context.Context, string, string) error
}

// OwnerFile is public metadata containing an instance-bound opaque reference.
type OwnerFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Size *int64 `json:"size,omitempty"`
	// MutationAvailable means this file ID is bound to a usable version, not that access is granted.
	MutationAvailable bool `json:"mutation_available"`
}

// OwnerFilePage is a bounded directory page and opaque continuation.
type OwnerFilePage struct {
	Items      []OwnerFile `json:"items"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// OwnerDownload contains a complete, stable snapshot and its safe display name.
type OwnerDownload struct {
	Name string
	Data []byte
}

// OwnerRetainedRoot describes preserved data without exposing a filesystem path.
type OwnerRetainedRoot struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	State      string `json:"state"`
	RetainedAt string `json:"retained_at,omitempty"`
	Size       *int64 `json:"size,omitempty"`
}

// OwnerRetainedPage is a bounded page of detached roots.
type OwnerRetainedPage struct {
	Items      []OwnerRetainedRoot `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

// ownerFileRoutes registers owner-only operations behind the normal session gate.
func (s *Server) ownerFileRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/owner-files/{id}/browse", s.ownerBrowse)
	m.HandleFunc("POST /api/owner-files/{id}/upload", s.ownerUpload)
	m.HandleFunc("GET /api/owner-files/{id}/download/{file}", s.ownerDownload)
	m.HandleFunc("POST /api/owner-files/{id}/move/{file}", s.ownerMove)
	m.HandleFunc("POST /api/owner-files/{id}/delete/{file}", s.ownerDelete)
	m.HandleFunc("GET /api/managed-files/retained", s.ownerRetained)
	m.HandleFunc("POST /api/managed-files/retained/{root}/recover", s.ownerRecover)
	m.HandleFunc("POST /api/managed-files/retained/{root}/cleanup", s.ownerCleanup)
	m.HandleFunc("GET /api/file-accounts/{id}/endpoint-review", s.fileEndpointReview)
	m.HandleFunc("POST /api/file-accounts/{id}/endpoint-approval", s.fileEndpointApproval)
	m.HandleFunc("POST /api/file-accounts/{id}/endpoint-revoke", s.fileEndpointRevoke)
}

// ownerMove moves or renames a file using only scoped references and a name.
func (s *Server) ownerMove(w http.ResponseWriter, r *http.Request) {
	if !ownerID(r.PathValue("file"), false) {
		s.fail(w, http.StatusNotFound, "file not found")
		return
	}
	var body struct {
		DestinationFolderID *string `json:"destination_folder_id"`
		Name                string  `json:"name"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if body.DestinationFolderID == nil || !ownerID(*body.DestinationFolderID, true) ||
		(body.Name != "" && !ownerName(body.Name)) {
		s.fail(w, http.StatusBadRequest, "invalid destination folder or file name")
		return
	}
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassWrite) {
		return
	}
	if s.d.OwnerFileMutations == nil {
		s.fail(w, http.StatusNotImplemented, "moving files is not available yet")
		return
	}
	if err := s.d.OwnerFileMutations.Move(r.Context(), r.PathValue("id"), r.PathValue("file"), *body.DestinationFolderID, body.Name); err != nil {
		s.ownerFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownerDelete requires explicit confirmation and the account's delete access.
func (s *Server) ownerDelete(w http.ResponseWriter, r *http.Request) {
	if !ownerID(r.PathValue("file"), false) {
		s.fail(w, http.StatusNotFound, "file not found")
		return
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if !body.Confirm {
		s.fail(w, http.StatusBadRequest, "explicit confirmation is required")
		return
	}
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassDelete) {
		return
	}
	if s.d.OwnerFileMutations == nil {
		s.fail(w, http.StatusNotImplemented, "deleting files is not available yet")
		return
	}
	if err := s.d.OwnerFileMutations.Delete(r.Context(), r.PathValue("id"), r.PathValue("file")); err != nil {
		s.ownerFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownerUploadPath identifies exactly the upload endpoint for the body cap.
func ownerUploadPath(path string) bool {
	p := strings.Split(path, "/")
	return len(p) == 5 && p[0] == "" && p[1] == "api" && p[2] == "owner-files" && slug(p[3]) && p[4] == "upload"
}

// ownerID validates a public opaque reference, never a path.
func ownerID(id string, optional bool) bool {
	if id == "" {
		return optional
	}
	if len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ownerName accepts a single safe display name rather than a relative path.
func ownerName(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\:") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ownerQuery checks permitted query parameters and supplies a bounded page size.
func ownerQuery(r *http.Request, allowed ...string) (map[string]string, int, bool) {
	keys := map[string]bool{"limit": true}
	for _, key := range allowed {
		keys[key] = true
	}
	values := map[string]string{}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, 0, false
	}
	for key, v := range query {
		if !keys[key] || len(v) != 1 {
			return nil, 0, false
		}
		values[key] = v[0]
	}
	limit := 50
	if v, ok := values["limit"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return nil, 0, false
		}
		limit = n
	}
	return values, limit, true
}

// ownerAccount checks the current files account and its shared access level.
func (s *Server) ownerAccount(w http.ResponseWriter, r *http.Request, id, class string) bool {
	if !slug(id) {
		s.fail(w, http.StatusNotFound, "file account not found")
		return false
	}
	in, err := s.instanceOf(r.Context(), id, files.Adapter)
	if err != nil {
		s.fail(w, http.StatusNotFound, "file account not found")
		return false
	}
	if !in.Enabled || in.ApprovedDigest != in.PluginDigest {
		s.fail(w, http.StatusConflict, "the file account is off or needs approval")
		return false
	}
	if !pluginmeta.AccessAllows(files.Adapter, in.Access, class) {
		s.fail(w, http.StatusForbidden, "the file account access level does not permit this action")
		return false
	}
	return true
}

// ownerReady reports unavailable wiring without implying the action succeeded.
func (s *Server) ownerReady(w http.ResponseWriter) bool {
	if s.d.OwnerFiles == nil {
		s.fail(w, http.StatusNotImplemented, "file browsing and retained-data actions are not available yet")
		return false
	}
	return true
}

// ownerFailure maps only known error categories to path-free public messages.
func (s *Server) ownerFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrOwnerUnsupported):
		s.fail(w, http.StatusNotImplemented, "this file operation is not supported")
	case errors.Is(err, ErrOwnerNotFound):
		s.fail(w, http.StatusNotFound, "file or retained data not found")
	case errors.Is(err, ErrOwnerConflict):
		s.fail(w, http.StatusConflict, "the file or account changed; refresh and try again")
	case errors.Is(err, ErrOwnerUncertain):
		s.fail(w, http.StatusConflict, "the outcome is uncertain; check before retrying")
	case errors.Is(err, ErrOwnerQuota):
		s.fail(w, http.StatusInsufficientStorage, "not enough managed storage is available")
	case errors.Is(err, ErrOwnerTooLarge):
		s.fail(w, http.StatusRequestEntityTooLarge, "the file is over the transfer limit")
	case errors.Is(err, ErrOwnerDenied):
		s.fail(w, http.StatusForbidden, "the file account access level does not permit this action")
	case errors.Is(err, ErrOwnerUnavailable):
		s.fail(w, http.StatusServiceUnavailable, "file storage is temporarily unavailable")
	case errors.Is(err, ErrOwnerInvalid):
		s.fail(w, http.StatusBadRequest, "invalid file request")
	default:
		s.fail(w, http.StatusBadGateway, "the file operation could not be completed")
	}
}

// ownerFileOK checks bounded metadata before it is sent to the browser.
func ownerFileOK(f OwnerFile) bool {
	return ownerID(f.ID, false) && ownerName(f.Name) && (f.Kind == "file" || f.Kind == "folder") &&
		(f.Size == nil || *f.Size >= 0) && (!f.MutationAvailable || f.Kind == "file")
}

// ownerBrowse returns one validated page without private backend locators.
func (s *Server) ownerBrowse(w http.ResponseWriter, r *http.Request) {
	q, limit, ok := ownerQuery(r, "folder_id", "cursor")
	if !ok || !ownerID(q["folder_id"], true) || !ownerID(q["cursor"], true) {
		s.fail(w, http.StatusBadRequest, "invalid file page")
		return
	}
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassRead) || !s.ownerReady(w) {
		return
	}
	page, err := s.d.OwnerFiles.Browse(r.Context(), r.PathValue("id"), q["folder_id"], q["cursor"], limit)
	if err != nil {
		s.ownerFailure(w, err)
		return
	}
	if len(page.Items) > limit || !ownerID(page.NextCursor, true) ||
		(page.NextCursor != "" && (page.NextCursor == q["cursor"] || len(page.Items) == 0)) {
		s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
		return
	}
	for i := range page.Items {
		if !ownerFileOK(page.Items[i]) {
			s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
			return
		}
		page.Items[i].Name = s.redact(page.Items[i].Name)
	}
	if page.Items == nil {
		page.Items = []OwnerFile{}
	}
	s.json(w, http.StatusOK, page)
}

// ownerTransferSlot limits concurrent memory-backed uploads and downloads.
func (s *Server) ownerTransferSlot(w http.ResponseWriter) bool {
	select {
	case s.fileTransfers <- struct{}{}:
		return true
	default:
		s.fail(w, http.StatusServiceUnavailable, "too many file transfers; try again")
		return false
	}
}

// ownerUpload creates one bounded file and never accepts a path as a name.
func (s *Server) ownerUpload(w http.ResponseWriter, r *http.Request) {
	q, _, ok := ownerQuery(r, "parent_id", "name")
	if !ok || q["limit"] != "" || !ownerID(q["parent_id"], true) || !ownerName(q["name"]) {
		s.fail(w, http.StatusBadRequest, "invalid file name or folder")
		return
	}
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassWrite) || !s.ownerReady(w) || !s.ownerTransferSlot(w) {
		return
	}
	defer func() { <-s.fileTransfers }()
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/octet-stream" {
		s.fail(w, http.StatusUnsupportedMediaType, "send file bytes as application/octet-stream")
		return
	}
	if r.ContentLength > ownerTransferLimit {
		s.fail(w, http.StatusRequestEntityTooLarge, "the file is over 50 MiB")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, ownerTransferLimit+1))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "could not read upload")
		return
	}
	if len(data) > ownerTransferLimit {
		s.fail(w, http.StatusRequestEntityTooLarge, "the file is over 50 MiB")
		return
	}
	file, err := s.d.OwnerFiles.Upload(r.Context(), r.PathValue("id"), q["parent_id"], q["name"], data)
	if err != nil {
		s.ownerFailure(w, err)
		return
	}
	if !ownerFileOK(file) || file.Kind != "file" {
		s.fail(w, http.StatusConflict, "upload outcome is uncertain; refresh before retrying")
		return
	}
	file.Name = s.redact(file.Name)
	s.json(w, http.StatusCreated, file)
}

// ownerDownload returns only bounded bytes as an attachment, never inline HTML.
func (s *Server) ownerDownload(w http.ResponseWriter, r *http.Request) {
	if !ownerID(r.PathValue("file"), false) {
		s.fail(w, http.StatusNotFound, "file not found")
		return
	}
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassRead) || !s.ownerReady(w) || !s.ownerTransferSlot(w) {
		return
	}
	defer func() { <-s.fileTransfers }()
	result, err := s.d.OwnerFiles.Download(r.Context(), r.PathValue("id"), r.PathValue("file"))
	if err != nil {
		s.ownerFailure(w, err)
		return
	}
	if !ownerName(result.Name) || len(result.Data) > ownerTransferLimit {
		s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": s.redact(result.Name)}))
	h.Set("Content-Security-Policy", artifactCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Length", strconv.Itoa(len(result.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result.Data)
}

// ownerRetained lists bounded detached-root metadata independently of plugins.
func (s *Server) ownerRetained(w http.ResponseWriter, r *http.Request) {
	q, limit, ok := ownerQuery(r, "cursor")
	if !ok || !ownerID(q["cursor"], true) {
		s.fail(w, http.StatusBadRequest, "invalid retained-data page")
		return
	}
	if !s.ownerReady(w) {
		return
	}
	page, err := s.d.OwnerFiles.Retained(r.Context(), q["cursor"], limit)
	if err != nil {
		s.ownerFailure(w, err)
		return
	}
	if len(page.Items) > limit || !ownerID(page.NextCursor, true) ||
		(page.NextCursor != "" && (page.NextCursor == q["cursor"] || len(page.Items) == 0)) {
		s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
		return
	}
	for i := range page.Items {
		root := &page.Items[i]
		if root.RetainedAt != "" {
			if _, err := time.Parse(time.RFC3339, root.RetainedAt); err != nil {
				s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
				return
			}
		}
		if !ownerID(root.ID, false) || !ownerName(root.Label) || len(root.RetainedAt) > 64 ||
			(root.State != "retained" && root.State != "cleanup_pending" && root.State != "cleanup_failed") ||
			(root.Size != nil && *root.Size < 0) {
			s.fail(w, http.StatusBadGateway, "the file operation returned invalid data")
			return
		}
		root.Label = s.redact(root.Label)
		if s.redact(root.RetainedAt) != root.RetainedAt {
			root.RetainedAt = ""
		}
	}
	if page.Items == nil {
		page.Items = []OwnerRetainedRoot{}
	}
	s.json(w, http.StatusOK, page)
}

// ownerRecover attaches preserved data only after backend eligibility checks.
func (s *Server) ownerRecover(w http.ResponseWriter, r *http.Request) {
	if !ownerID(r.PathValue("root"), false) {
		s.fail(w, http.StatusNotFound, "retained data not found")
		return
	}
	var body struct {
		InstanceID string `json:"instance_id"`
	}
	if !s.readJSON(w, r, &body) || !s.ownerAccount(w, r, body.InstanceID, pluginmeta.ClassWrite) || !s.ownerReady(w) {
		return
	}
	if err := s.d.OwnerFiles.Recover(r.Context(), r.PathValue("root"), body.InstanceID); err != nil {
		s.ownerFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ownerCleanup queues deletion only after an explicit confirmation.
func (s *Server) ownerCleanup(w http.ResponseWriter, r *http.Request) {
	if !ownerID(r.PathValue("root"), false) {
		s.fail(w, http.StatusNotFound, "retained data not found")
		return
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if !body.Confirm {
		s.fail(w, http.StatusBadRequest, "explicit confirmation is required")
		return
	}
	if !s.ownerReady(w) {
		return
	}
	if err := s.d.OwnerFiles.Cleanup(r.Context(), r.PathValue("root")); err != nil {
		s.ownerFailure(w, err)
		return
	}
	s.json(w, http.StatusAccepted, map[string]string{"state": "cleanup_pending"})
}
