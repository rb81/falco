// Package library is Falco's reference library: files the user adds once and
// the agent can later search and read by tool. A file is kept as its original
// bytes (for re-indexing), converted to text in the background by
// internal/docconv, and stored as a content item of kind "library", so the
// existing chunking, keyword search and embedding queue serve it.
//
// Rules this package enforces:
//   - limits: 50 MiB per file, 2 GiB of originals in total, 2 MiB of text per
//     file, and the same bytes are stored once (dedupe by hash);
//   - scope: a file has an optional workspace tag. A chat in workspace W sees
//     W's files and global files; a chat with no workspace sees global files
//     only. Scope is applied in every read, so a tool cannot reach other files;
//   - nothing is sent to an agent or worker on its own, and file text is
//     always labelled untrusted data;
//   - deleting a file removes the original, its text, chunks and vectors in
//     one transaction.
//
// See docs/library.md.
package library

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"falco/internal/content"
	"falco/internal/docconv"
)

// Kind is the content kind under which file text is indexed.
const Kind = "library"

// Limits.
const (
	// MaxFileBytes is the largest file that can be added.
	MaxFileBytes = docconv.MaxInputBytes
	// DefaultQuota is the most original bytes the library keeps in total.
	DefaultQuota int64 = 2 << 30
	// MaxFiles bounds how many files the library holds, so lists stay small.
	MaxFiles = 10000
	// MaxNameBytes bounds a file name.
	MaxNameBytes = 255
)

// File statuses. A file is searchable by keyword as soon as it is ready; its
// meaning search follows as the embedding queue works through its chunks.
const (
	StatusQueued     = "queued"
	StatusConverting = "converting"
	StatusReady      = "ready"
	StatusFailed     = "failed"
)

// Errors a caller can test with errors.Is. Their text is safe to show.
var (
	ErrInvalid   = errors.New("library: invalid request")
	ErrTooLarge  = errors.New("library: file is larger than 50 MiB")
	ErrQuota     = errors.New("library: not enough space left in the library")
	ErrFull      = errors.New("library: too many files")
	ErrNotFound  = errors.New("library: file not found")
	ErrWorkspace = errors.New("library: workspace not found")
	ErrNotReady  = errors.New("library: file is not ready yet")
)

// File describes one library file. The original bytes are never part of it.
type File struct {
	ID        string
	Name      string
	Format    string
	Size      int64
	Workspace string // empty means global
	Status    string
	// Reason says why a failed file failed.
	Reason string
	// Units is the page, sheet or slide count when the format has one.
	Units int
	// TextBytes is the size of the converted text; Truncated says it was cut.
	TextBytes int
	Truncated bool
	// Chunks is how many chunks the text has; Embedded how many of them can
	// be found by meaning already.
	Chunks, Embedded int
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Usage is what the library holds against its quota.
type Usage struct {
	Files int
	Bytes int64
	Quota int64
}

// Store reads and writes the library in a migrated database.
type Store struct {
	db      *sql.DB
	content *content.Store
	// Quota is read at every add, so a test or a setting may change it.
	Quota int64

	addMu  sync.Mutex // makes the quota check and the insert one step
	wake   chan struct{}
	search Searcher
}

// New returns a store with the default quota.
func New(db *sql.DB) *Store {
	return &Store{db: db, content: content.New(db), Quota: DefaultQuota, wake: make(chan struct{}, 1)}
}

// wakeUp tells the indexer to look for work now.
func (s *Store) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// newID returns a random file id.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("library id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// CleanName reduces an uploaded name to a plain one-line file name: no folder
// parts, no control characters, at most MaxNameBytes. The name is only a label;
// it is never used as a path.
func CleanName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	name = strings.TrimSpace(name)
	for len(name) > MaxNameBytes {
		_, n := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-n]
	}
	if name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

// Add stores a file and queues it for conversion. The type is checked at once
// by its bytes, so an unsupported file is refused with a reason (the errors of
// internal/docconv). If the same bytes are already in the library, that file
// is returned with duplicate true and nothing is added. workspace is the tag,
// or empty for a global file.
func (s *Store) Add(ctx context.Context, name string, data []byte, workspace string) (f File, duplicate bool, err error) {
	if len(data) == 0 || len(workspace) > 128 || !utf8.ValidString(workspace) {
		return File{}, false, ErrInvalid
	}
	if len(data) > MaxFileBytes {
		return File{}, false, ErrTooLarge
	}
	format, err := docconv.Detect(data)
	if err != nil {
		return File{}, false, err
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	id, err := newID()
	if err != nil {
		return File{}, false, err
	}
	s.addMu.Lock()
	defer s.addMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return File{}, false, fmt.Errorf("add library file: %w", err)
	}
	defer tx.Rollback()
	var existing string
	switch err := tx.QueryRowContext(ctx, `SELECT id FROM library_files WHERE hash = ?`, hash).Scan(&existing); {
	case err == nil:
		_ = tx.Rollback()
		f, err := s.Get(ctx, existing)
		return f, true, err
	case !errors.Is(err, sql.ErrNoRows):
		return File{}, false, fmt.Errorf("add library file: %w", err)
	}
	if workspace != "" {
		var ok int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, workspace).Scan(&ok); err != nil {
			return File{}, false, fmt.Errorf("add library file: %w", err)
		}
		if ok == 0 {
			return File{}, false, ErrWorkspace
		}
	}
	var files int
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(size), 0) FROM library_files`).Scan(&files, &used); err != nil {
		return File{}, false, fmt.Errorf("add library file: %w", err)
	}
	if files >= MaxFiles {
		return File{}, false, ErrFull
	}
	if used+int64(len(data)) > s.Quota {
		return File{}, false, ErrQuota
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var tag any
	if workspace != "" {
		tag = workspace
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_files(id, name, format, size, hash, workspace_id, status, data, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?)`, id, CleanName(name), string(format), len(data), hash, tag, data, now, now); err != nil {
		return File{}, false, fmt.Errorf("add library file: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return File{}, false, fmt.Errorf("add library file: %w", err)
	}
	s.wakeUp()
	f, err = s.Get(ctx, id)
	return f, false, err
}

// fileColumns is the SELECT list for File, with the chunk counts. The original
// bytes are never selected.
const fileColumns = `f.id, f.name, f.format, f.size, ifnull(f.workspace_id, ''), f.status, f.reason, f.units, f.text_bytes, f.truncated,
 f.created_at, f.updated_at,
 (SELECT ifnull(sum(i.chunk_count), 0) FROM content_items i WHERE i.kind = 'library' AND i.ref = f.id),
 (SELECT count(*) FROM content_chunks c JOIN content_items i ON i.id = c.item_id
   WHERE i.kind = 'library' AND i.ref = f.id AND c.embed_state = 'done')`

// scanFile reads one row selected with fileColumns.
func scanFile(sc interface{ Scan(...any) error }) (File, error) {
	var f File
	var created, updated string
	if err := sc.Scan(&f.ID, &f.Name, &f.Format, &f.Size, &f.Workspace, &f.Status, &f.Reason, &f.Units, &f.TextBytes, &f.Truncated,
		&created, &updated, &f.Chunks, &f.Embedded); err != nil {
		return File{}, err
	}
	f.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	f.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return f, nil
}

// Get returns one file.
func (s *Store) Get(ctx context.Context, id string) (File, error) {
	f, err := scanFile(s.db.QueryRowContext(ctx, `SELECT `+fileColumns+` FROM library_files f WHERE f.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrNotFound
	}
	if err != nil {
		return File{}, fmt.Errorf("read library file: %w", err)
	}
	return f, nil
}

// Visible limits a listing to what a chat may see. The zero value is the
// "no workspace" chat: global files only.
type Visible struct {
	// Workspace adds that workspace's files to the global ones.
	Workspace string
	// All shows every file (the Library page, which belongs to the user).
	All bool
	// Only narrows the listing to exactly one tag: the Workspace's own files, or
	// the global ones when Workspace is empty. It is for the settings screens.
	Only bool
}

// where returns the SQL condition for a visibility on the files table "f".
func (v Visible) where() (string, []any) {
	if v.All {
		return "1 = 1", nil
	}
	if v.Only {
		if v.Workspace == "" {
			return "f.workspace_id IS NULL", nil
		}
		return "f.workspace_id = ?", []any{v.Workspace}
	}
	return "(f.workspace_id IS NULL OR f.workspace_id = ?)", []any{v.Workspace}
}

// List returns files newest first, with offset and limit (at most 500).
func (s *Store) List(ctx context.Context, v Visible, offset, limit int) ([]File, error) {
	if offset < 0 || limit < 1 || limit > 500 {
		return nil, ErrInvalid
	}
	cond, args := v.where()
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns+` FROM library_files f WHERE `+cond+`
		ORDER BY f.created_at DESC, f.id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("list library files: %w", err)
	}
	defer rows.Close()
	var out []File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, fmt.Errorf("list library files: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Count returns how many files the visibility allows.
func (s *Store) Count(ctx context.Context, v Visible) (int, error) {
	cond, args := v.where()
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM library_files f WHERE `+cond, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count library files: %w", err)
	}
	return n, nil
}

// HasFiles reports whether the library holds any ready file the visibility allows.
func (s *Store) HasFiles(ctx context.Context, v Visible) (bool, error) {
	cond, args := v.where()
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM library_files f WHERE f.status = 'ready' AND `+cond+`)`, args...).Scan(&n)
	return n == 1, err
}

// LibraryAvailable reports whether any file is ready to be searched. The agent
// tools are offered only then.
func (s *Store) LibraryAvailable(ctx context.Context) bool {
	ok, err := s.HasFiles(ctx, Visible{All: true})
	return err == nil && ok
}

// Usage reports the files and bytes held and the quota.
func (s *Store) Usage(ctx context.Context) (Usage, error) {
	u := Usage{Quota: s.Quota}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(size), 0) FROM library_files`).Scan(&u.Files, &u.Bytes); err != nil {
		return Usage{}, fmt.Errorf("library usage: %w", err)
	}
	return u, nil
}

// Delete removes a file: the original, its text, chunks and vectors, in one
// transaction. A conversion in progress notices and drops its result.
func (s *Store) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete library file: %w", err)
	}
	defer tx.Rollback()
	n, err := deleteTx(ctx, tx, `id = ?`, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// deleteTx deletes the files matching a condition on library_files, with their
// content items (chunks and vectors go with them by cascade). It returns how
// many files were deleted.
func deleteTx(ctx context.Context, tx *sql.Tx, cond string, args ...any) (int64, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref IN (SELECT id FROM library_files WHERE `+cond+`)`,
		append([]any{Kind}, args...)...); err != nil {
		return 0, fmt.Errorf("delete library text: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM library_files WHERE `+cond, args...)
	if err != nil {
		return 0, fmt.Errorf("delete library file: %w", err)
	}
	return res.RowsAffected()
}

// Reindex queues a file for conversion again. Its current text stays
// searchable until the new text replaces it.
func (s *Store) Reindex(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE library_files SET status = 'queued', reason = '', updated_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("reindex library file: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.wakeUp()
	return nil
}

// SetWorkspace changes a file's tag; empty makes it global. Its indexed text
// moves with it, so search scope follows at once.
func (s *Store) SetWorkspace(ctx context.Context, id, workspace string) error {
	if len(workspace) > 128 || !utf8.ValidString(workspace) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("tag library file: %w", err)
	}
	defer tx.Rollback()
	var tag any
	if workspace != "" {
		var ok int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, workspace).Scan(&ok); err != nil {
			return fmt.Errorf("tag library file: %w", err)
		}
		if ok == 0 {
			return ErrWorkspace
		}
		tag = workspace
	}
	res, err := tx.ExecContext(ctx, `UPDATE library_files SET workspace_id = ? WHERE id = ?`, tag, id)
	if err != nil {
		return fmt.Errorf("tag library file: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE content_items SET workspace = ? WHERE kind = ? AND ref = ?`, workspace, Kind, id); err != nil {
		return fmt.Errorf("tag library file: %w", err)
	}
	return tx.Commit()
}

// querier is what both *sql.DB and *sql.Tx offer.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// CountWorkspace counts the files tagged with a workspace, in a transaction or
// not. Workspace deletion uses it to know whether the user must choose.
func CountWorkspace(ctx context.Context, q querier, workspace string) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE workspace_id = ?`, workspace).Scan(&n); err != nil {
		return 0, fmt.Errorf("count workspace library files: %w", err)
	}
	return n, nil
}

// PurgeWorkspaceTx deletes every file tagged with a workspace, with its text
// and vectors. Workspace deletion calls it when the user chose to delete them.
func PurgeWorkspaceTx(ctx context.Context, tx *sql.Tx, workspace string) error {
	_, err := deleteTx(ctx, tx, `workspace_id = ?`, workspace)
	return err
}

// PromoteWorkspaceTx makes every file tagged with a workspace global, with its
// indexed text. Workspace deletion calls it when the user chose to keep them.
func PromoteWorkspaceTx(ctx context.Context, tx *sql.Tx, workspace string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE content_items SET workspace = '' WHERE kind = ? AND workspace = ?`, Kind, workspace); err != nil {
		return fmt.Errorf("promote workspace library files: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE library_files SET workspace_id = NULL WHERE workspace_id = ?`, workspace); err != nil {
		return fmt.Errorf("promote workspace library files: %w", err)
	}
	return nil
}
