// This file handles per-workspace Library context modes and exact extracted text.
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ContextMode decides whether a workspace adds a Library file as a reference
// or includes its complete extracted text in chat context.
type ContextMode string

const (
	// ContextReference adds a compact file reference to the chat context.
	ContextReference ContextMode = "reference"
	// ContextFullText adds the complete extracted text to the chat context.
	ContextFullText ContextMode = "full_text"
)

var (
	// ErrContextNotReady means the file is still queued or being converted.
	ErrContextNotReady = errors.New("library: full-text extraction is not ready")
	// ErrContextFailed means extracting the file text failed.
	ErrContextFailed = errors.New("library: full-text extraction failed")
	// ErrContextTruncated means extraction did not retain the complete source text.
	ErrContextTruncated = errors.New("library: extracted text is incomplete")
	// ErrContextMissing means the ready file has no complete stored extracted text.
	ErrContextMissing = errors.New("library: extracted text is missing")
	// ErrContextBudget means selected full text cannot fit the caller's byte limit.
	ErrContextBudget = errors.New("library: selected full text exceeds the context budget")
	// ErrContextMedia means the file is media (an image or audio file) and has
	// no text to extract, so its workspace link can only be a reference.
	ErrContextMedia = errors.New("library: an image or audio file has no text, so its link can only be a reference")
)

// MaxWorkspaceContextBytes bounds the full-text data loaded for one workspace.
const MaxWorkspaceContextBytes = 512 << 10

// WorkspaceFile is a file linked to one workspace, including that link's
// context mode. Text is filled only by WorkspaceContext for full-text links.
type WorkspaceFile struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Format    string      `json:"format"`
	Status    string      `json:"status"`
	Reason    string      `json:"reason,omitempty"`
	TextBytes int         `json:"text_bytes"`
	Truncated bool        `json:"truncated"`
	Mode      ContextMode `json:"mode"`
	Text      string      `json:"text"`
}

// contextReader is the subset shared by a database handle and transaction.
type contextReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// workspaceFiles checks the workspace and returns its current linked files.
func (s *Store) workspaceFiles(ctx context.Context, q contextReader, workspaceID string) ([]WorkspaceFile, error) {
	if workspaceID == "" {
		return nil, ErrWorkspace
	}
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = ?)`, workspaceID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check Library workspace: %w", err)
	}
	if exists == 0 {
		return nil, ErrWorkspace
	}
	rows, err := q.QueryContext(ctx, `SELECT f.id, f.name, f.format, f.status, f.reason, f.text_bytes, f.truncated, t.context_mode
		FROM library_file_workspaces t JOIN library_files f ON f.id = t.file_id
		WHERE t.workspace_id = ? ORDER BY f.name COLLATE NOCASE, f.name, f.id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list workspace Library context: %w", err)
	}
	defer rows.Close()
	files := make([]WorkspaceFile, 0)
	for rows.Next() {
		var file WorkspaceFile
		if err := rows.Scan(&file.ID, &file.Name, &file.Format, &file.Status, &file.Reason, &file.TextBytes, &file.Truncated, &file.Mode); err != nil {
			return nil, fmt.Errorf("read workspace Library context: %w", err)
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read workspace Library context: %w", err)
	}
	return files, nil
}

// WorkspaceFiles returns the linked files and saved context mode for a workspace.
func (s *Store) WorkspaceFiles(ctx context.Context, workspaceID string) ([]WorkspaceFile, error) {
	return s.workspaceFiles(ctx, s.db, workspaceID)
}

// SetWorkspaceFileMode changes one existing workspace/file link's context
// mode. A media file (an image or audio file) has no text to extract, so full
// text is refused with ErrContextMedia and the link stays a reference; the
// mode could only fail later at reply time otherwise.
func (s *Store) SetWorkspaceFileMode(ctx context.Context, workspaceID, fileID string, mode ContextMode) error {
	if mode != ContextReference && mode != ContextFullText {
		return ErrInvalid
	}
	if workspaceID == "" || fileID == "" {
		return ErrInvalid
	}
	if mode == ContextFullText {
		var format string
		err := s.db.QueryRowContext(ctx, `SELECT f.format FROM library_file_workspaces t
			JOIN library_files f ON f.id = t.file_id
			WHERE t.workspace_id = ? AND t.file_id = ?`, workspaceID, fileID).Scan(&format)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check Library file format: %w", err)
		}
		if err == nil && IsMedia(format) {
			return ErrContextMedia
		}
		// No such link: fall through to the update below, which reports the
		// missing workspace or file like every other mode change.
	}
	res, err := s.db.ExecContext(ctx, `UPDATE library_file_workspaces SET context_mode = ?
		WHERE workspace_id = ? AND file_id = ?`, string(mode), workspaceID, fileID)
	if err != nil {
		return fmt.Errorf("set workspace Library context mode: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check workspace Library context mode: %w", err)
	}
	if n == 0 {
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = ?)`, workspaceID).Scan(&exists); err != nil {
			return fmt.Errorf("check Library workspace: %w", err)
		}
		if exists == 0 {
			return ErrWorkspace
		}
		return ErrNotFound
	}
	return nil
}

// WorkspaceContext returns the workspace links and reads full-text selections
// atomically, without truncating, substituting or converting any text.
func (s *Store) WorkspaceContext(ctx context.Context, workspaceID string) ([]WorkspaceFile, error) {
	return s.WorkspaceContextWithBudget(ctx, workspaceID, MaxWorkspaceContextBytes)
}

// WorkspaceContextWithBudget returns selected links while bounding total full
// text loaded from the database to maxTextBytes.
func (s *Store) WorkspaceContextWithBudget(ctx context.Context, workspaceID string, maxTextBytes int) ([]WorkspaceFile, error) {
	if maxTextBytes < 0 {
		return nil, ErrInvalid
	}
	maxTextBytes = min(maxTextBytes, MaxWorkspaceContextBytes)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin workspace Library context read: %w", err)
	}
	defer tx.Rollback()

	files, err := s.workspaceFiles(ctx, tx, workspaceID)
	if err != nil {
		return nil, err
	}
	remaining := maxTextBytes
	for i := range files {
		if files[i].Mode != ContextFullText {
			continue
		}
		if IsMedia(files[i].Format) {
			// Backstop for a link saved as full text before media became
			// reference-only: media has no text, so the reply stops with a
			// clear error instead of substituting a reference.
			return nil, fmt.Errorf("%w: %s (%s)", ErrNoText, files[i].Name, files[i].ID)
		}
		if err := checkFullTextState(&files[i]); err != nil {
			return nil, err
		}
		if files[i].TextBytes < 0 {
			return nil, fmt.Errorf("%w: %s (%s) has invalid text size", ErrContextMissing, files[i].Name, files[i].ID)
		}
		if files[i].TextBytes > remaining {
			return nil, fmt.Errorf("%w: %s (%s) requires %d bytes; %d remain",
				ErrContextBudget, files[i].Name, files[i].ID, files[i].TextBytes, remaining)
		}
		if err := readFullText(ctx, tx, &files[i], remaining); err != nil {
			return nil, err
		}
		remaining -= len(files[i].Text)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("finish workspace Library context read: %w", err)
	}
	return files, nil
}

// checkFullTextState rejects extraction states that cannot provide complete text.
func checkFullTextState(file *WorkspaceFile) error {
	switch file.Status {
	case StatusQueued, StatusConverting:
		return fmt.Errorf("%w: %s (%s)", ErrContextNotReady, file.Name, file.ID)
	case StatusFailed:
		reason := file.Reason
		if reason == "" {
			reason = "the file could not be converted"
		}
		return fmt.Errorf("%w: %s (%s): %s", ErrContextFailed, file.Name, file.ID, reason)
	case StatusReady:
	default:
		return fmt.Errorf("%w: %s (%s) has an unknown file status", ErrContextMissing, file.Name, file.ID)
	}
	if file.Truncated {
		return fmt.Errorf("%w: %s (%s)", ErrContextTruncated, file.Name, file.ID)
	}
	return nil
}

// readFullText loads every stored chunk and rejects missing or over-budget text.
func readFullText(ctx context.Context, q contextReader, file *WorkspaceFile, maxBytes int) error {
	var itemID int64
	var byteCount, chunkCount int
	var truncated bool
	err := q.QueryRowContext(ctx, `SELECT id, bytes, chunk_count, truncated FROM content_items
		WHERE kind = ? AND ref = ?`, Kind, file.ID).Scan(&itemID, &byteCount, &chunkCount, &truncated)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s (%s)", ErrContextMissing, file.Name, file.ID)
	}
	if err != nil {
		return fmt.Errorf("read extracted Library text metadata: %w", err)
	}
	if truncated {
		return fmt.Errorf("%w: %s (%s)", ErrContextTruncated, file.Name, file.ID)
	}

	rows, err := q.QueryContext(ctx, `SELECT number, text FROM content_chunks WHERE item_id = ? ORDER BY number`, itemID)
	if err != nil {
		return fmt.Errorf("read extracted Library text: %w", err)
	}
	defer rows.Close()
	var text []byte
	want := 1
	for rows.Next() {
		var number int
		var chunk string
		if err := rows.Scan(&number, &chunk); err != nil {
			return fmt.Errorf("read extracted Library text: %w", err)
		}
		if number != want {
			return fmt.Errorf("%w: %s (%s) has incomplete chunks", ErrContextMissing, file.Name, file.ID)
		}
		if len(text)+len(chunk) > maxBytes {
			return fmt.Errorf("%w: %s (%s)", ErrContextBudget, file.Name, file.ID)
		}
		text = append(text, chunk...)
		want++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read extracted Library text: %w", err)
	}
	if want-1 != chunkCount || len(text) != byteCount {
		return fmt.Errorf("%w: %s (%s) has incomplete chunks", ErrContextMissing, file.Name, file.ID)
	}
	file.Text = string(text)
	return nil
}
