// Package library is Falco's reference library: files the user adds once and
// the agent can later search and read by tool. A file is kept as its original
// bytes (for re-indexing), converted to text in the background by
// internal/docconv, and stored as a content item of kind "library", so the
// existing chunking, keyword search and embedding queue serve it.
//
// Rules this package enforces:
//   - limits: 50 MiB per file, 2 GiB of originals in total, 2 MiB of text per
//     file, and the same bytes are stored once (dedupe by hash);
//   - workspace tags are kept as rows of library_file_workspaces. Callers may
//     filter listings by tag, while chat tools can reach every Library file;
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
	// ErrLastTag means a tag removal would leave the file with no workspace and
	// the caller did not say whether to delete the file or make it global.
	ErrLastTag  = errors.New("library: that is the file's last workspace; choose to delete the file or make it global")
	ErrNotReady = errors.New("library: file is not ready yet")
	// ErrNoText means the file is media (an image or audio file) and has no
	// text to read or search.
	ErrNoText = errors.New("library: this file is an image or audio file; it has no text to read")
)

// File describes one library file. The original bytes are never part of it.
type File struct {
	ID     string
	Name   string
	Format string
	Size   int64
	// Workspaces lists the workspace ids the file is tagged with, sorted. Empty
	// means the file is global.
	Workspaces []string
	Status     string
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
	// Author says who added the file: AuthorUser or AuthorAgent.
	Author string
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
	if name == "" || name == "." || name == ".." || name == "/" {
		return "file"
	}
	return name
}

// Upload describes what adding a file did.
type Upload struct {
	File File
	// Duplicate is true when the same bytes were already in the library; the
	// existing file is returned and nothing new is stored.
	Duplicate bool
	// TagsChanged is true when a duplicate upload changed the file's tags.
	TagsChanged bool
}

// Add stores a file and queues it for conversion. It is Upload without the tag
// change report: it returns the file and whether it was a duplicate.
func (s *Store) Add(ctx context.Context, name string, data []byte, workspace string) (File, bool, error) {
	u, err := s.Upload(ctx, name, data, workspace)
	return u.File, u.Duplicate, err
}

// Upload stores a file and queues it for conversion. The type is checked at
// once by its bytes, so an unsupported file is refused with a reason (the
// errors of internal/docconv). workspace is the tag asked for, or empty for a
// global file. If the same bytes are already in the library, nothing is stored
// and no quota is used: the existing file is returned and the request is
// merged into its tags. A requested workspace is added unless the file is
// global (it already covers every chat) or already has it; a global request
// makes the file global.
func (s *Store) Upload(ctx context.Context, name string, data []byte, workspace string) (Upload, error) {
	return s.upload(ctx, name, data, workspace, AuthorUser, true)
}

// SaveFromChat saves a new global file or claims an existing duplicate for the
// user without changing its workspace links or their context modes.
func (s *Store) SaveFromChat(ctx context.Context, name string, data []byte) (Upload, error) {
	return s.upload(ctx, name, data, "", AuthorUser, false)
}

// upload stores the file with the given author. Only explicit uploads merge a
// duplicate's tags, and only the user can take ownership of an existing file.
// Media (images and audio on the artifact allow-list) is accepted too: it has
// no text to extract, so it is stored ready at once and never queued for
// conversion.
func (s *Store) upload(ctx context.Context, name string, data []byte, workspace, author string, mergeDuplicateTags bool) (Upload, error) {
	if len(data) == 0 || len(workspace) > 128 || !utf8.ValidString(workspace) {
		return Upload{}, ErrInvalid
	}
	if len(data) > MaxFileBytes {
		return Upload{}, ErrTooLarge
	}
	format, err := docconv.Detect(data)
	media := false
	if err != nil {
		// Not a document: allowed media is kept for its bytes, anything else
		// is refused with the converter's reason.
		if mime := mediaFormat(data); mime != "" {
			format, media = docconv.Format(mime), true
		} else {
			return Upload{}, err
		}
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	id, err := newID()
	if err != nil {
		return Upload{}, err
	}
	s.addMu.Lock()
	defer s.addMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Upload{}, fmt.Errorf("add library file: %w", err)
	}
	defer tx.Rollback()
	if workspace != "" {
		if err := requireWorkspaces(ctx, tx, []string{workspace}); err != nil {
			return Upload{}, err
		}
	}
	var existing string
	var existingSize int64
	var existingData []byte
	switch err := tx.QueryRowContext(ctx, `SELECT id, size, data FROM library_files WHERE hash = ?`, hash).Scan(&existing, &existingSize, &existingData); {
	case err == nil:
		if err := verifyOriginal(existingData, existingSize, hash); err != nil {
			return Upload{}, err
		}
		changed := false
		if mergeDuplicateTags {
			if changed, err = mergeTag(ctx, tx, existing, workspace); err != nil {
				return Upload{}, err
			}
		}
		if author == AuthorUser {
			// The user adding the same bytes makes the file theirs, so the agent can no longer delete it unasked.
			if _, err := tx.ExecContext(ctx, `UPDATE library_files SET author = 'user' WHERE id = ?`, existing); err != nil {
				return Upload{}, fmt.Errorf("add library file: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return Upload{}, fmt.Errorf("add library file: %w", err)
		}
		f, err := s.Get(ctx, existing)
		return Upload{File: f, Duplicate: true, TagsChanged: changed}, err
	case !errors.Is(err, sql.ErrNoRows):
		return Upload{}, fmt.Errorf("add library file: %w", err)
	}
	var files int
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(size), 0) FROM library_files`).Scan(&files, &used); err != nil {
		return Upload{}, fmt.Errorf("add library file: %w", err)
	}
	if files >= MaxFiles {
		return Upload{}, ErrFull
	}
	if used+int64(len(data)) > s.Quota {
		return Upload{}, ErrQuota
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Media has no text to extract: it is ready at once and never queued.
	status := StatusQueued
	if media {
		status = StatusReady
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_files(id, name, format, size, hash, status, data, created_at, updated_at, author)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, CleanName(name), string(format), len(data), hash, status, data, now, now, author); err != nil {
		return Upload{}, fmt.Errorf("add library file: %w", err)
	}
	if workspace != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_file_workspaces(file_id, workspace_id) VALUES (?, ?)`, id, workspace); err != nil {
			return Upload{}, fmt.Errorf("add library file: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Upload{}, fmt.Errorf("add library file: %w", err)
	}
	if !media {
		s.wakeUp()
	}
	f, err := s.Get(ctx, id)
	return Upload{File: f}, err
}

// mergeTag applies a duplicate upload's requested workspace to a file's tags
// (see Upload) and reports whether the tags changed.
func mergeTag(ctx context.Context, tx *sql.Tx, id, workspace string) (bool, error) {
	var tags, has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(workspace_id = ?), 0) FROM library_file_workspaces WHERE file_id = ?`, workspace, id).Scan(&tags, &has); err != nil {
		return false, fmt.Errorf("merge library tags: %w", err)
	}
	switch {
	case workspace == "" && tags > 0:
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_file_workspaces WHERE file_id = ?`, id); err != nil {
			return false, fmt.Errorf("merge library tags: %w", err)
		}
		return true, nil
	case workspace != "" && tags > 0 && has == 0:
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_file_workspaces(file_id, workspace_id) VALUES (?, ?)`, id, workspace); err != nil {
			return false, fmt.Errorf("merge library tags: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// requireWorkspaces checks that every workspace id exists.
func requireWorkspaces(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		if id == "" || len(id) > 128 || !utf8.ValidString(id) {
			return ErrInvalid
		}
		var ok int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, id).Scan(&ok); err != nil {
			return fmt.Errorf("check workspace: %w", err)
		}
		if ok == 0 {
			return ErrWorkspace
		}
	}
	return nil
}

// fileColumns is the SELECT list for File, with the chunk counts. The original
// bytes are never selected.
const fileColumns = `f.id, f.name, f.format, f.size, f.status, f.reason, f.units, f.text_bytes, f.truncated,
 f.created_at, f.updated_at, f.author,
 (SELECT ifnull(sum(i.chunk_count), 0) FROM content_items i WHERE i.kind = 'library' AND i.ref = f.id),
 (SELECT count(*) FROM content_chunks c JOIN content_items i ON i.id = c.item_id
   WHERE i.kind = 'library' AND i.ref = f.id AND c.embed_state = 'done')`

// scanFile reads one row selected with fileColumns.
func scanFile(sc interface{ Scan(...any) error }) (File, error) {
	var f File
	var created, updated string
	if err := sc.Scan(&f.ID, &f.Name, &f.Format, &f.Size, &f.Status, &f.Reason, &f.Units, &f.TextBytes, &f.Truncated,
		&created, &updated, &f.Author, &f.Chunks, &f.Embedded); err != nil {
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
	files := []File{f}
	if _, err := s.attachTags(ctx, files); err != nil {
		return File{}, err
	}
	return files[0], nil
}

// Original returns a file's stored bytes and the metadata needed to serve them.
func (s *Store) Original(ctx context.Context, id string) (File, []byte, error) {
	var f File
	var data []byte
	var hash string
	err := s.db.QueryRowContext(ctx, `SELECT id, name, format, size, hash, data FROM library_files WHERE id = ?`, id).
		Scan(&f.ID, &f.Name, &f.Format, &f.Size, &hash, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, nil, ErrNotFound
	}
	if err != nil {
		return File{}, nil, fmt.Errorf("read library original: %w", err)
	}
	if err := verifyOriginal(data, f.Size, hash); err != nil {
		return File{}, nil, err
	}
	return f, data, nil
}

// verifyOriginal refuses damaged bytes before they can be returned or indexed.
func verifyOriginal(data []byte, size int64, hash string) error {
	sum := sha256.Sum256(data)
	if int64(len(data)) != size || hex.EncodeToString(sum[:]) != hash {
		return errors.New("library: stored original failed integrity verification")
	}
	return nil
}

// WorkspaceRef names one workspace a file is tagged with.
type WorkspaceRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// attachTags fills Workspaces on each file with one query, and returns the
// tags with their workspace names by file id (for scope descriptions).
func (s *Store) attachTags(ctx context.Context, files []File) (map[string][]WorkspaceRef, error) {
	refs := make(map[string][]WorkspaceRef, len(files))
	if len(files) == 0 {
		return refs, nil
	}
	ids := make([]string, len(files))
	args := make([]any, len(files))
	for i, f := range files {
		ids[i], args[i] = f.ID, f.ID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.file_id, t.workspace_id, w.name FROM library_file_workspaces t
		JOIN workspaces w ON w.id = t.workspace_id WHERE t.file_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)
		ORDER BY t.file_id, t.workspace_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read library tags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var file string
		var ref WorkspaceRef
		if err := rows.Scan(&file, &ref.ID, &ref.Name); err != nil {
			return nil, fmt.Errorf("read library tags: %w", err)
		}
		refs[file] = append(refs[file], ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read library tags: %w", err)
	}
	for i := range files {
		files[i].Workspaces = []string{}
		for _, r := range refs[files[i].ID] {
			files[i].Workspaces = append(files[i].Workspaces, r.ID)
		}
	}
	return refs, nil
}

// tagged is the SQL for "file f has a tag for workspace ?".
const tagged = `EXISTS (SELECT 1 FROM library_file_workspaces t WHERE t.file_id = f.id AND t.workspace_id = ?)`

// global is the SQL for "file f has no tag".
const global = `NOT EXISTS (SELECT 1 FROM library_file_workspaces t WHERE t.file_id = f.id)`

// Visible limits a listing or read to a workspace view. Chat tools use All
// because workspace tags organize files rather than restrict access.
type Visible struct {
	// Workspace adds that workspace's files to the global ones unless Only is set.
	Workspace string
	// All shows every file, as used by chat tools and the Library page.
	All bool
	// Only narrows the listing to exactly one tag: Workspace's files, or the
	// global ones when Workspace is empty. It is for settings screens.
	Only bool
}

// where returns the SQL condition for a visibility on the files table "f".
func (v Visible) where() (string, []any) {
	if v.All {
		return "1 = 1", nil
	}
	if v.Only {
		if v.Workspace == "" {
			return global, nil
		}
		return tagged, []any{v.Workspace}
	}
	return "(" + global + " OR " + tagged + ")", []any{v.Workspace}
}

// allows reports whether the visibility may see a file with these tags.
func (v Visible) allows(tags []string) bool {
	if v.All || len(tags) == 0 {
		return true
	}
	for _, t := range tags {
		if t == v.Workspace {
			return true
		}
	}
	return false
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list library files: %w", err)
	}
	rows.Close()
	if _, err := s.attachTags(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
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
// searchable until the new text replaces it. A media file has no text to
// convert, so re-indexing it changes nothing and succeeds.
func (s *Store) Reindex(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE library_files SET status = 'queued', reason = '', updated_at = ?
		WHERE id = ? AND format NOT LIKE 'image/%' AND format NOT LIKE 'audio/%'`,
		time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("reindex library file: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Either the file is gone, or it is media and needs no conversion.
		var media int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE id = ? AND (format LIKE 'image/%' OR format LIKE 'audio/%')`, id).Scan(&media); err != nil {
			return fmt.Errorf("reindex library file: %w", err)
		}
		if media == 0 {
			return ErrNotFound
		}
		return nil
	}
	s.wakeUp()
	return nil
}

// maxTags bounds how many workspaces one file can be tagged with.
const maxTags = 200

// SetWorkspaces replaces a file's tags with the given workspaces. An empty
// list makes the file global. Global and workspace tags never coexist: a
// global file has no tag rows. Search visibility checks these tags directly,
// so changes apply without re-indexing. Existing links keep their context modes.
func (s *Store) SetWorkspaces(ctx context.Context, id string, workspaces []string) error {
	if len(workspaces) > maxTags {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(workspaces))
	var ids []string
	for _, w := range workspaces {
		if !seen[w] {
			seen[w] = true
			ids = append(ids, w)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("tag library file: %w", err)
	}
	defer tx.Rollback()
	if err := requireWorkspaces(ctx, tx, ids); err != nil {
		return err
	}
	if err := fileExists(ctx, tx, id); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT workspace_id FROM library_file_workspaces WHERE file_id = ?`, id)
	if err != nil {
		return fmt.Errorf("read library file tags: %w", err)
	}
	var current []string
	for rows.Next() {
		var workspace string
		if err := rows.Scan(&workspace); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read library file tags: %w", err)
		}
		current = append(current, workspace)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read library file tags: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read library file tags: %w", err)
	}
	for _, workspace := range current {
		if seen[workspace] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_file_workspaces WHERE file_id = ? AND workspace_id = ?`, id, workspace); err != nil {
			return fmt.Errorf("untag library file: %w", err)
		}
	}
	for _, w := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_file_workspaces(file_id, workspace_id) VALUES (?, ?)
			ON CONFLICT(file_id, workspace_id) DO NOTHING`, id, w); err != nil {
			return fmt.Errorf("tag library file: %w", err)
		}
	}
	return tx.Commit()
}

// fileExists returns ErrNotFound when no file has the id.
func fileExists(ctx context.Context, tx *sql.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE id = ?`, id).Scan(&n); err != nil {
		return fmt.Errorf("read library file: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// LastTag says what to do when removing a workspace tag would leave the file
// with no tag. There is no default: the caller must choose.
type LastTag string

// The choices for a removal that would orphan a file.
const (
	LastTagUnset  LastTag = ""
	LastTagDelete LastTag = "delete"
	LastTagGlobal LastTag = "global"
)

// RemoveWorkspace takes one workspace tag off a file. A file that is global,
// or not tagged with that workspace, is left as it is. If the tag is the
// file's last one, whenLast decides: delete the file, make it global, or (not
// chosen) refuse with ErrLastTag and change nothing. deleted reports that the
// file was removed.
func (s *Store) RemoveWorkspace(ctx context.Context, id, workspace string, whenLast LastTag) (deleted bool, err error) {
	if whenLast != LastTagUnset && whenLast != LastTagDelete && whenLast != LastTagGlobal || workspace == "" || len(workspace) > 128 {
		return false, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("untag library file: %w", err)
	}
	defer tx.Rollback()
	if err := fileExists(ctx, tx, id); err != nil {
		return false, err
	}
	var tags, has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), ifnull(sum(workspace_id = ?), 0) FROM library_file_workspaces WHERE file_id = ?`, workspace, id).Scan(&tags, &has); err != nil {
		return false, fmt.Errorf("untag library file: %w", err)
	}
	switch {
	case has == 0:
		return false, nil
	case tags > 1 || whenLast == LastTagGlobal:
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_file_workspaces WHERE file_id = ? AND workspace_id = ?`, id, workspace); err != nil {
			return false, fmt.Errorf("untag library file: %w", err)
		}
	case whenLast == LastTagDelete:
		if _, err := deleteTx(ctx, tx, `id = ?`, id); err != nil {
			return false, err
		}
		deleted = true
	default:
		return false, ErrLastTag
	}
	return deleted, tx.Commit()
}

// querier is what both *sql.DB and *sql.Tx offer.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// orphans is the SQL condition (on library_files, no alias) for files whose
// only tag is the workspace given as the argument.
const orphans = `id IN (SELECT t.file_id FROM library_file_workspaces t WHERE t.workspace_id = ?
	AND NOT EXISTS (SELECT 1 FROM library_file_workspaces o WHERE o.file_id = t.file_id AND o.workspace_id <> t.workspace_id))`

// CountWorkspace counts the files that deleting a workspace would leave with
// no tag, in a transaction or not. Files with other tags are not counted.
func CountWorkspace(ctx context.Context, q querier, workspace string) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM library_files WHERE `+orphans, workspace).Scan(&n); err != nil {
		return 0, fmt.Errorf("count workspace library files: %w", err)
	}
	return n, nil
}

// PurgeWorkspaceTx deletes the files tagged only with a workspace, with their
// text and vectors, and removes the workspace's tag from the others. Workspace
// callers can use it when the files themselves should be deleted.
func PurgeWorkspaceTx(ctx context.Context, tx *sql.Tx, workspace string) error {
	if _, err := deleteTx(ctx, tx, orphans, workspace); err != nil {
		return err
	}
	return dropTagsTx(ctx, tx, workspace)
}

// PromoteWorkspaceTx makes the files tagged only with a workspace global and
// removes the workspace's tag from the others. Workspace deletion calls it
// before deleting the workspace row.
func PromoteWorkspaceTx(ctx context.Context, tx *sql.Tx, workspace string) error {
	// Dropping the tag of an orphan leaves it with no rows, which is global.
	return dropTagsTx(ctx, tx, workspace)
}

// dropTagsTx removes every tag for a workspace.
func dropTagsTx(ctx context.Context, tx *sql.Tx, workspace string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM library_file_workspaces WHERE workspace_id = ?`, workspace); err != nil {
		return fmt.Errorf("drop workspace library tags: %w", err)
	}
	return nil
}
