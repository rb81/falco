// This file holds what the chat agent may do to the Library beyond reading:
// add a text file, edit a file it added, and delete files. The agent may only
// change files it authored. A delete of any other file is filed as a request
// that waits for the user's approval; nothing the user added is ever changed
// or removed on the agent's word alone.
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

	"falco/internal/docconv"
)

// Who added a file.
const (
	AuthorUser  = "user"
	AuthorAgent = "agent"
)

// Delete request states.
const (
	DeletePending  = "pending"
	DeleteApproved = "approved"
	DeleteRejected = "rejected"
)

// MaxPendingDeletes bounds the requests waiting for the user.
const MaxPendingDeletes = 50

// Agent-side errors. Their text is safe to show the agent.
var (
	// ErrNotAgentFile means the agent tried to edit a file it did not author.
	ErrNotAgentFile = errors.New("library: only files the agent added can be edited; add a new file instead")
	// ErrNotText means agent-written content is not plain text.
	ErrNotText = errors.New("library: the agent can only write plain text or Markdown")
	// ErrSameContent means another file already holds exactly these bytes.
	ErrSameContent = errors.New("library: another file already has exactly this content")
	// ErrTooManyRequests means too many deletions are waiting for the user.
	ErrTooManyRequests = errors.New("library: too many deletions are waiting for the user's approval")
)

// DeleteRequest is a deletion the agent asked for.
type DeleteRequest struct {
	ID        int64  `json:"id"`
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name"`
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
	Request *DeleteRequest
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
	u, err := s.upload(ctx, agentName(name), data, "", AuthorAgent)
	return u.File, u.Duplicate, err
}

// EditForAgent replaces the text (and optionally the name) of a file the agent
// added. The file is converted and indexed again; its old text stays
// searchable until the new text is ready.
func (s *Store) EditForAgent(ctx context.Context, id, name, text string) (File, error) {
	data := []byte(text)
	if err := checkText(data); err != nil {
		return File{}, err
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	s.addMu.Lock()
	defer s.addMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	defer tx.Rollback()
	var author, oldName string
	var oldSize int64
	switch err := tx.QueryRowContext(ctx, `SELECT author, name, size FROM library_files WHERE id = ?`, id).Scan(&author, &oldName, &oldSize); {
	case errors.Is(err, sql.ErrNoRows):
		return File{}, ErrNotFound
	case err != nil:
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	if author != AuthorAgent {
		return File{}, ErrNotAgentFile
	}
	var other int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE hash = ? AND id <> ?`, hash, id).Scan(&other); err != nil {
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	if other > 0 {
		return File{}, ErrSameContent
	}
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT ifnull(sum(size), 0) FROM library_files WHERE id <> ?`, id).Scan(&used); err != nil {
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	if used+int64(len(data)) > s.Quota {
		return File{}, ErrQuota
	}
	if name == "" {
		name = oldName
	} else {
		name = agentName(name)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE library_files SET name = ?, size = ?, hash = ?, data = ?, format = 'text', status = 'queued', reason = '', updated_at = ? WHERE id = ?`,
		name, len(data), hash, data, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return File{}, fmt.Errorf("edit library file: %w", err)
	}
	s.wakeUp()
	return s.Get(ctx, id)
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
	err = s.db.QueryRowContext(ctx, `SELECT id FROM library_delete_requests WHERE file_id = ? AND status = 'pending'`, id).Scan(&existing)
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

const requestCols = `id, file_id, file_name, status, created_at, decided_at`

// scanRequest reads one request row and writes its summary.
func scanRequest(sc interface{ Scan(...any) error }) (DeleteRequest, error) {
	var r DeleteRequest
	if err := sc.Scan(&r.ID, &r.FileID, &r.FileName, &r.Status, &r.CreatedAt, &r.DecidedAt); err != nil {
		return DeleteRequest{}, err
	}
	r.Summary = fmt.Sprintf("Delete %q from the Library", r.FileName)
	return r, nil
}

// getRequest loads one request.
func (s *Store) getRequest(ctx context.Context, id int64) (DeleteRequest, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, `SELECT `+requestCols+` FROM library_delete_requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// ListDeleteRequests returns requests with the given status (all if empty),
// oldest first.
func (s *Store) ListDeleteRequests(ctx context.Context, status string, limit int) ([]DeleteRequest, error) {
	if err := s.sweepRequests(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+requestCols+` FROM library_delete_requests WHERE (? = '' OR status = ?) ORDER BY id LIMIT ?`, status, status, limit)
	if err != nil {
		return nil, fmt.Errorf("list library delete requests: %w", err)
	}
	defer rows.Close()
	out := []DeleteRequest{}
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

// decideRequest records a decision, only for a request still pending.
func (s *Store) decideRequest(ctx context.Context, id int64, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE library_delete_requests SET status = ?, decided_at = ? WHERE id = ? AND status = 'pending'`,
		status, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("decide library delete request: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RejectDelete discards a pending request; the file stays.
func (s *Store) RejectDelete(ctx context.Context, id int64) error {
	return s.decideRequest(ctx, id, DeleteRejected)
}

// ApproveDelete deletes the file a pending request names. If the file is
// already gone the request is closed as rejected and ErrNotFound returned.
func (s *Store) ApproveDelete(ctx context.Context, id int64) error {
	r, err := s.getRequest(ctx, id)
	if err != nil {
		return err
	}
	if r.Status != DeletePending {
		return ErrNotFound
	}
	if err := s.Delete(ctx, r.FileID); err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = s.decideRequest(ctx, id, DeleteRejected)
		}
		return err
	}
	return s.decideRequest(ctx, id, DeleteApproved)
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
