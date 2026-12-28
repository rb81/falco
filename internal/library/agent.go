// This file holds what the chat agent may do to the Library beyond reading:
// add a text file, edit files and delete files. It changes files it authored
// freely. An edit or delete of any other file is filed as a request that waits
// for the user's approval; nothing the user added is ever changed or removed
// on the agent's word alone.
package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"falco/internal/approvals"
	"falco/internal/docconv"
)

// Who added a file.
const (
	AuthorUser  = "user"
	AuthorAgent = "agent"
)

// Request kinds.
const (
	RequestDelete = "delete"
	RequestEdit   = "edit"
)

// Request states.
const (
	DeletePending  = "pending"
	DeleteApproved = "approved"
	DeleteRejected = "rejected"
)

// MaxPendingDeletes bounds the requests (deletions and edits) waiting for the user.
const MaxPendingDeletes = 50

// MaxRequestBytes caps the proposed text one waiting edit request may hold.
// Without it, each of the MaxPendingDeletes waiting requests could store up to
// MaxFileBytes in library_delete_requests.content, outside the library quota;
// with it they hold at most 50 MiB together. A larger proposal is refused
// whole, never truncated, so an approved edit always applies complete text.
const MaxRequestBytes = 1 << 20

// Agent-side errors. Their text is safe to show the agent.
var (
	// ErrNotText means agent-written content is not plain text.
	ErrNotText = errors.New("library: the agent can only write plain text or Markdown")
	// ErrSameContent means another file already holds exactly these bytes.
	ErrSameContent = errors.New("library: another file already has exactly this content")
	// ErrTooManyRequests means too many deletions are waiting for the user.
	ErrTooManyRequests = errors.New("library: too many changes are waiting for the user's approval")
	// ErrRequestTooLarge means the proposed text is too big to hold in a
	// waiting edit request.
	ErrRequestTooLarge = errors.New("library: the proposed text is over the 1 MiB edit-request limit")
)

// ChangeRequest is a deletion or an edit the agent asked for.
type ChangeRequest struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	// NewName and Preview describe an edit: the proposed name (empty keeps the
	// name) and the first 4,000 characters of the proposed text.
	NewName   string `json:"new_name,omitempty"`
	Preview   string `json:"preview,omitempty"`
	Summary   string `json:"summary"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	DecidedAt string `json:"decided_at"`
}

// AgentDeleteResult says what DeleteForAgent did.
type AgentDeleteResult struct {
	// Deleted is true when the file was removed at once (the agent added it).
	Deleted bool
	// Request is set when the user's approval is needed instead.
	Request *ChangeRequest
}

// AgentEditResult says what EditForAgent did.
type AgentEditResult struct {
	// File is the edited file, set when the agent added it and it changed at once.
	File File
	// Request is set when the file is the user's and their approval is needed.
	Request *ChangeRequest
}

// agentName gives a name an extension so the user can tell what it is: files
// the agent writes are text, so a name with none gets ".md".
func agentName(name string) string {
	name = CleanName(name)
	if path.Ext(name) == "" || strings.HasSuffix(name, ".") {
		name = strings.TrimSuffix(name, ".") + ".md"
	}
	return CleanName(name)
}

// checkText accepts only content that is plain text, whatever its name says.
func checkText(data []byte) error {
	if len(data) == 0 {
		return ErrInvalid
	}
	if len(data) > MaxFileBytes {
		return ErrTooLarge
	}
	f, err := docconv.Detect(data)
	if err != nil || f != docconv.Text {
		return ErrNotText
	}
	return nil
}

// AddForAgent adds a text file the agent wrote, recorded as the agent's. If a
// file with the same bytes exists, it is returned unchanged (duplicate true)
// and keeps its author.
func (s *Store) AddForAgent(ctx context.Context, name, text string) (File, bool, error) {
	data := []byte(text)
	if err := checkText(data); err != nil {
		return File{}, false, err
	}
	u, err := s.upload(ctx, agentName(name), data, "", AuthorAgent, false)
	return u.File, u.Duplicate, err
}

// AddFileForAgent adds a file the agent generated, in any format the converter
// supports (PDF, text, Markdown, CSV, docx, xlsx, pptx, OpenDocument) or an
// allowed media type (image or audio, kept for its bytes with no text),
// recorded as the agent's. The bytes decide the type; the name is a label
// cleaned by the Library's rules. If a file with the same bytes exists, it is
// returned unchanged (duplicate true) and keeps its author, so the agent can
// never claim a file the owner added.
func (s *Store) AddFileForAgent(ctx context.Context, name string, data []byte) (File, bool, error) {
	if len(data) == 0 {
		return File{}, false, ErrInvalid
	}
	if len(data) > MaxFileBytes {
		return File{}, false, ErrTooLarge
	}
	if _, err := docconv.Detect(data); err != nil {
		if mediaFormat(data) == "" {
			return File{}, false, err
		}
	}
	u, err := s.upload(ctx, CleanName(name), data, "", AuthorAgent, false)
	return u.File, u.Duplicate, err
}

// EditForAgent replaces the text (and optionally the name) of a file. A file
// the agent added changes at once: it is converted and indexed again, and its
// old text stays searchable until the new text is ready. For any other file a
// request is filed (one per file; a newer one replaces the older) and nothing
// changes until the user approves.
func (s *Store) EditForAgent(ctx context.Context, id, name, text string) (AgentEditResult, error) {
	data := []byte(text)
	if err := checkText(data); err != nil {
		return AgentEditResult{}, err
	}
	f, err := s.Get(ctx, id)
	if err != nil {
		return AgentEditResult{}, err
	}
	if f.Author == AuthorAgent {
		err := s.applyEdit(ctx, id, name, data, true)
		if err == nil {
			f, err = s.Get(ctx, id)
			return AgentEditResult{File: f}, err
		}
		if !errors.Is(err, errNotAgentFile) {
			return AgentEditResult{}, err
		}
	}
	if name != "" {
		name = agentName(name)
	}
	return s.fileEditRequest(ctx, f, name, data)
}

// fileEditRequest files (or replaces) the pending edit request for a file the
// agent did not add, holding the proposed name and text for the owner. One
// request per file; a newer one replaces the older. The proposed text is
// capped at MaxRequestBytes so waiting requests stay inside a small, fixed
// budget next to the library quota; a larger proposal is refused whole.
func (s *Store) fileEditRequest(ctx context.Context, f File, name string, data []byte) (AgentEditResult, error) {
	if len(data) > MaxRequestBytes {
		return AgentEditResult{}, ErrRequestTooLarge
	}
	if err := s.sweepRequests(ctx); err != nil {
		return AgentEditResult{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var existing int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM library_delete_requests WHERE file_id = ? AND kind = 'edit' AND status = 'pending'`, f.ID).Scan(&existing)
	switch {
	case err == nil:
		if _, err := s.db.ExecContext(ctx, `UPDATE library_delete_requests SET new_name = ?, content = ?, file_name = ?, created_at = ? WHERE id = ?`,
			name, data, f.Name, now, existing); err != nil {
			return AgentEditResult{}, fmt.Errorf("edit library file: %w", err)
		}
		r, err := s.getRequest(ctx, existing)
		return AgentEditResult{Request: &r}, err
	case !errors.Is(err, sql.ErrNoRows):
		return AgentEditResult{}, fmt.Errorf("edit library file: %w", err)
	}
	n, err := s.CountPendingDeletes(ctx)
	if err != nil {
		return AgentEditResult{}, err
	}
	if n >= MaxPendingDeletes {
		return AgentEditResult{}, ErrTooManyRequests
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO library_delete_requests(file_id, file_name, kind, new_name, content, status, created_at) VALUES (?, ?, 'edit', ?, ?, 'pending', ?)`,
		f.ID, f.Name, name, data, now)
	if err != nil {
		return AgentEditResult{}, fmt.Errorf("edit library file: %w", err)
	}
	rid, _ := res.LastInsertId()
	r, err := s.getRequest(ctx, rid)
	return AgentEditResult{Request: &r}, err
}

// errNotAgentFile is internal: the file's author changed to the user between
// the check and the edit, so the edit must become a request.
var errNotAgentFile = errors.New("library: file was not added by the agent")

// applyEdit replaces a file's text and name and queues it for indexing. When
// agentOnly is set it refuses a file whose author is not the agent, checked
// under the same lock the upload takes.
func (s *Store) applyEdit(ctx context.Context, id, name string, data []byte, agentOnly bool) error {
	s.addMu.Lock()
	defer s.addMu.Unlock()
	return s.applyEditLocked(ctx, id, name, data, agentOnly)
}

// applyEditLocked is applyEdit without taking addMu, for callers that already
// hold it across a whole read-compute-write (see EditLinesForAgent).
func (s *Store) applyEditLocked(ctx context.Context, id, name string, data []byte, agentOnly bool) error {
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	// No addMu here: the caller holds it (applyEdit takes it, EditLinesForAgent
	// holds it across its whole read-compute-write).
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("edit library file: %w", err)
	}
	defer tx.Rollback()
	var author, oldName string
	switch err := tx.QueryRowContext(ctx, `SELECT author, name FROM library_files WHERE id = ?`, id).Scan(&author, &oldName); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("edit library file: %w", err)
	}
	if agentOnly && author != AuthorAgent {
		return errNotAgentFile
	}
	var other int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE hash = ? AND id <> ?`, hash, id).Scan(&other); err != nil {
		return fmt.Errorf("edit library file: %w", err)
	}
	if other > 0 {
		return ErrSameContent
	}
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT ifnull(sum(size), 0) FROM library_files WHERE id <> ?`, id).Scan(&used); err != nil {
		return fmt.Errorf("edit library file: %w", err)
	}
	if used+int64(len(data)) > s.Quota {
		return ErrQuota
	}
	if name == "" {
		name = oldName
	} else {
		name = agentName(name)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE library_files SET name = ?, size = ?, hash = ?, data = ?, format = 'text', status = 'queued', reason = '', updated_at = ? WHERE id = ?`,
		name, len(data), hash, data, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
		return fmt.Errorf("edit library file: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("edit library file: %w", err)
	}
	s.wakeUp()
	return nil
}

// DeleteForAgent deletes a file the agent added at once. For any other file it
// files a request (one per file at a time) and deletes nothing.
func (s *Store) DeleteForAgent(ctx context.Context, id string) (AgentDeleteResult, error) {
	f, err := s.Get(ctx, id)
	if err != nil {
		return AgentDeleteResult{}, err
	}
	// The author is checked inside the delete itself, under the same lock the
	// upload takes, so a user claiming the file in between cannot be missed.
	deleted, err := s.deleteAgentFile(ctx, id)
	if err != nil {
		return AgentDeleteResult{}, err
	}
	if deleted {
		return AgentDeleteResult{Deleted: true}, nil
	}
	if err := s.sweepRequests(ctx); err != nil {
		return AgentDeleteResult{}, err
	}
	var existing int64
	err = s.db.QueryRowContext(ctx, `SELECT id FROM library_delete_requests WHERE file_id = ? AND kind = 'delete' AND status = 'pending'`, id).Scan(&existing)
	if err == nil {
		r, err := s.getRequest(ctx, existing)
		return AgentDeleteResult{Request: &r}, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AgentDeleteResult{}, fmt.Errorf("delete library file: %w", err)
	}
	n, err := s.CountPendingDeletes(ctx)
	if err != nil {
		return AgentDeleteResult{}, err
	}
	if n >= MaxPendingDeletes {
		return AgentDeleteResult{}, ErrTooManyRequests
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO library_delete_requests(file_id, file_name, status, created_at) VALUES (?, ?, 'pending', ?)`,
		id, f.Name, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return AgentDeleteResult{}, fmt.Errorf("delete library file: %w", err)
	}
	rid, _ := res.LastInsertId()
	r, err := s.getRequest(ctx, rid)
	return AgentDeleteResult{Request: &r}, err
}

// sweepRequests closes pending requests whose file is already gone (the user
// deleted it, or a workspace removal did), so nobody is asked about nothing.
func (s *Store) sweepRequests(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE library_delete_requests SET status = 'rejected', decided_at = ?
		WHERE status = 'pending' AND file_id NOT IN (SELECT id FROM library_files)`, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("close library delete requests: %w", err)
	}
	return nil
}

const requestCols = `id, kind, file_id, file_name, new_name, substr(CAST(ifnull(content, x'') AS TEXT), 1, 4000), status, created_at, decided_at`

// scanRequest reads one request row and writes its summary.
func scanRequest(sc interface{ Scan(...any) error }) (ChangeRequest, error) {
	var r ChangeRequest
	if err := sc.Scan(&r.ID, &r.Kind, &r.FileID, &r.FileName, &r.NewName, &r.Preview, &r.Status, &r.CreatedAt, &r.DecidedAt); err != nil {
		return ChangeRequest{}, err
	}
	r.Preview = strings.ToValidUTF8(r.Preview, "")
	if r.Kind == RequestEdit {
		r.Summary = fmt.Sprintf("Replace the text of %q in the Library", r.FileName)
		if r.NewName != "" && r.NewName != r.FileName {
			r.Summary += fmt.Sprintf(" and rename it to %q", r.NewName)
		}
	} else {
		r.Summary = fmt.Sprintf("Delete %q from the Library", r.FileName)
	}
	return r, nil
}

// getRequest loads one request.
func (s *Store) getRequest(ctx context.Context, id int64) (ChangeRequest, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, `SELECT `+requestCols+` FROM library_delete_requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// ListDeleteRequests returns requests with the given status (all if empty),
// oldest first.
func (s *Store) ListDeleteRequests(ctx context.Context, status string, limit int) ([]ChangeRequest, error) {
	if err := s.sweepRequests(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+requestCols+` FROM library_delete_requests WHERE (? = '' OR status = ?) ORDER BY id LIMIT ?`, status, status, limit)
	if err != nil {
		return nil, fmt.Errorf("list library delete requests: %w", err)
	}
	defer rows.Close()
	out := []ChangeRequest{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountPendingDeletes counts the requests waiting for the user.
func (s *Store) CountPendingDeletes(ctx context.Context) (int, error) {
	if err := s.sweepRequests(ctx); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM library_delete_requests WHERE status = 'pending'`).Scan(&n)
	return n, err
}

// decideRequest records a decision and its immutable receipt, only for a
// request still pending. The note explains an automatic outcome (the file was
// already gone); a user decision carries none.
func (s *Store) decideRequest(ctx context.Context, id int64, status, note string) error {
	r, err := s.getRequest(ctx, id)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("decide library delete request: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE library_delete_requests SET status = ?, decided_at = ? WHERE id = ? AND status = 'pending'`,
		status, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("decide library delete request: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	decision := approvals.DecisionRejected
	if status == DeleteApproved {
		decision = approvals.DecisionApproved
	}
	if err := approvals.Record(ctx, tx, approvals.Receipt{
		Kind: approvals.KindLibrary, Source: fmt.Sprintf("library_delete_requests:%d", id),
		Summary: r.Summary, RequestedBy: "agent", Decision: decision, Note: note,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// RejectDelete discards a pending request; the file stays.
func (s *Store) RejectDelete(ctx context.Context, id int64) error {
	return s.decideRequest(ctx, id, DeleteRejected, "")
}

// ApproveDelete carries out a pending request: it deletes the file, or for an
// edit replaces the file's text. If the file is already gone the request is
// closed as rejected and ErrNotFound returned.
func (s *Store) ApproveDelete(ctx context.Context, id int64) error {
	r, err := s.getRequest(ctx, id)
	if err != nil {
		return err
	}
	if r.Status != DeletePending {
		return ErrNotFound
	}
	if r.Kind == RequestEdit {
		err = s.approveEdit(ctx, id, r)
	} else {
		err = s.Delete(ctx, r.FileID)
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = s.decideRequest(ctx, id, DeleteRejected, "the file was already gone")
		}
		return err
	}
	return s.decideRequest(ctx, id, DeleteApproved, "")
}

// approveEdit applies the stored text of an edit request. The file keeps its author.
func (s *Store) approveEdit(ctx context.Context, id int64, r ChangeRequest) error {
	var data []byte
	if err := s.db.QueryRowContext(ctx, `SELECT content FROM library_delete_requests WHERE id = ?`, id).Scan(&data); err != nil {
		return fmt.Errorf("read library edit request: %w", err)
	}
	return s.applyEdit(ctx, r.FileID, r.NewName, data, false)
}

// deleteAgentFile deletes the file only if the agent is still its author and
// reports whether it did.
func (s *Store) deleteAgentFile(ctx context.Context, id string) (bool, error) {
	s.addMu.Lock()
	defer s.addMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("delete library file: %w", err)
	}
	defer tx.Rollback()
	n, err := deleteTx(ctx, tx, `id = ? AND author = 'agent'`, id)
	if err != nil || n == 0 {
		return false, err
	}
	return true, tx.Commit()
}
