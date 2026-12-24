// Package results stores bounded worker output. The text itself lives in the
// content store (internal/content), which chunks and searches it; this package
// keeps the result's own facts: its task, tool and whether it is complete.
package results

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/artifacts"
	"falco/internal/content"
	"falco/internal/storage"
)

const (
	// DefaultChunkBytes is an approximate starting size, not a token count.
	DefaultChunkBytes = 8000
	// DefaultMaxBytes limits the text retained for one result.
	DefaultMaxBytes = 4 << 20
	maxResultBytes  = 16 << 20
	maxChunkBytes   = 64 << 10
	maxSearchBytes  = 1024
	maxPageSize     = 100
)

// Kind is the content kind under which result text is stored.
const Kind = "result"

// UploadTaskPrefix identifies results containing uploaded document text.
const UploadTaskPrefix = "upload:"

// ErrNotFound means the requested result does not exist.
var ErrNotFound = errors.New("result not found")

// Limits bounds stored content and the size of each searchable chunk.
type Limits struct {
	ChunkBytes int
	MaxBytes   int
}

// Store manages one SQLite database and its result index.
type Store struct {
	db      *sql.DB
	content *content.Store
	mu      sync.RWMutex // guards limits, which can change while the app runs
	limits  Limits
}

// SetChunkBytes changes the chunk size used for results saved from now on.
// Results already stored keep their chunks.
func (s *Store) SetChunkBytes(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 4 || n > maxChunkBytes || n > s.limits.MaxBytes {
		return errors.New("invalid chunk size")
	}
	s.limits.ChunkBytes = n
	return nil
}

// currentLimits returns the limits in force right now.
func (s *Store) currentLimits() Limits {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.limits
}

// Input describes a completed or incomplete output and its source.
type Input struct {
	TaskID     string
	Tool       string
	Text       string
	Incomplete bool
	Truncated  bool
	// Media holds generated images and audio. They are checked, stored in
	// the same transaction as the result and named at the end of its text.
	Media []artifacts.Item
}

// Result describes stored content without loading all of its text.
type Result struct {
	ID         string
	TaskID     string
	Tool       string
	CreatedAt  time.Time
	Bytes      int
	ChunkCount int
	Incomplete bool
	Truncated  bool
	// Artifacts lists the media stored with the result (set by Save only).
	Artifacts []artifacts.Meta
}

// Chunk is a numbered piece of a result.
type Chunk struct {
	ResultID string
	Number   int
	Text     string
}

// Open initializes or opens a database without replacing existing data.
func Open(ctx context.Context, path string, limits Limits) (*Store, error) {
	if path == "" || limits.ChunkBytes < 4 || limits.ChunkBytes > maxChunkBytes || limits.MaxBytes < 1 || limits.MaxBytes > maxResultBytes || limits.ChunkBytes > limits.MaxBytes {
		return nil, errors.New("invalid database path or result limits")
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open results database: %w", err)
	}
	return &Store{db: db, content: content.New(db), limits: limits}, nil
}

// Close releases the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// DatabasePath identifies the backing file so related stores can be matched.
func (s *Store) DatabasePath(ctx context.Context) (string, error) {
	return storage.DatabasePath(ctx, s.db)
}

// Save records a result and all of its search chunks in one transaction.
func (s *Store) Save(ctx context.Context, in Input) (Result, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, fmt.Errorf("begin save: %w", err)
	}
	defer tx.Rollback()
	result, err := s.SaveTx(ctx, tx, in)
	if err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, fmt.Errorf("commit result: %w", err)
	}
	return result, nil
}

// SaveTx saves a result inside the caller's transaction, which must use the
// same database as the store. The caller must commit or roll back the transaction.
func (s *Store) SaveTx(ctx context.Context, tx *sql.Tx, in Input) (Result, error) {
	if strings.TrimSpace(in.TaskID) == "" || !utf8.ValidString(in.Text) || !utf8.ValidString(in.TaskID) || !utf8.ValidString(in.Tool) || len(in.TaskID) > 1024 || len(in.Tool) > 1024 {
		return Result{}, errors.New("invalid result input")
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Result{}, fmt.Errorf("generate result ID: %w", err)
	}
	media, err := artifacts.Prepare(in.Media)
	if err != nil {
		return Result{}, fmt.Errorf("check media: %w", err)
	}
	limits := s.currentLimits()
	note := ""
	if len(media) > 0 {
		note = mediaNote(media)
	}
	// Reserve room for the entire footer under the content store's hard cap.
	textLimit := limits.MaxBytes
	if available := content.HardMaxBytes - len(note); textLimit > available {
		textLimit = available
	}
	if textLimit < 0 {
		return Result{}, errors.New("media footer exceeds content limit")
	}
	text := in.Text
	truncated := in.Truncated || len(text) > textLimit
	if len(text) > textLimit {
		end := textLimit
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	text += note
	result := Result{
		ID: hex.EncodeToString(idBytes), TaskID: in.TaskID, Tool: in.Tool,
		CreatedAt:  time.Now().UTC(),
		Incomplete: in.Incomplete || truncated, Truncated: truncated,
	}
	// The text goes to the content store first: its chunk count is part of the
	// result row, and a text that needs too many chunks is refused here.
	stored, err := content.SaveTx(ctx, tx, content.Item{Kind: Kind, Ref: result.ID, Title: shortTitle(in.Tool)}, text,
		content.Options{ChunkBytes: limits.ChunkBytes, MaxBytes: content.HardMaxBytes})
	if err != nil {
		return Result{}, fmt.Errorf("save result text: %w", err)
	}
	result.Bytes, result.ChunkCount = stored.Bytes, stored.ChunkCount
	_, err = tx.ExecContext(ctx, `INSERT INTO results
		(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, result.ID, result.TaskID, result.Tool,
		result.CreatedAt.Format(time.RFC3339Nano), result.Bytes, result.ChunkCount, result.Incomplete, result.Truncated)
	if err != nil {
		return Result{}, fmt.Errorf("save result: %w", err)
	}
	if err := artifacts.Insert(ctx, tx, in.TaskID, result.ID, media); err != nil {
		return Result{}, err
	}
	for _, m := range media {
		result.Artifacts = append(result.Artifacts, m.Meta)
	}
	return result, nil
}

// shortTitle cuts a tool name to the content title limit without splitting a
// UTF-8 character; the full name stays in the result row.
func shortTitle(tool string) string {
	const limit = 512
	if len(tool) <= limit {
		return tool
	}
	end := limit
	for end > 0 && !utf8.RuneStart(tool[end]) {
		end--
	}
	return tool[:end]
}

// mediaNote lists the stored media at the end of a result's text. It names
// each artifact by ID, type and size, never by content, so the text stays
// small and a reader (or the chat agent) can refer to the media by ID.
func mediaNote(media []artifacts.Prepared) string {
	var b strings.Builder
	b.WriteString("\n\nGenerated media (stored separately, not shown here):")
	for _, m := range media {
		b.WriteString("\n- " + artifacts.Reference(m.Meta))
	}
	return b.String()
}

// Info returns metadata without exposing the full stored output.
func (s *Store) Info(ctx context.Context, id string) (Result, error) {
	var result Result
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated
		FROM results WHERE id = ?`, id).Scan(&result.ID, &result.TaskID, &result.Tool,
		&created, &result.Bytes, &result.ChunkCount, &result.Incomplete, &result.Truncated)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, fmt.Errorf("read result: %w", err)
	}
	result.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Result{}, fmt.Errorf("parse result timestamp: %w", err)
	}
	return result, nil
}

// ListForTask returns the metadata of every result a task stored, oldest
// first, capped at 50 so the manifest stays bounded.
func (s *Store) ListForTask(ctx context.Context, taskID string) ([]Result, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated
		FROM results WHERE task_id = ? ORDER BY created_at LIMIT 50`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list results: %w", err)
	}
	defer rows.Close()
	var out []Result
	for rows.Next() {
		var r Result
		var created string
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Tool, &created, &r.Bytes, &r.ChunkCount, &r.Incomplete, &r.Truncated); err != nil {
			return nil, fmt.Errorf("scan result: %w", err)
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Read returns a bounded page of chunks, starting at a one-based number.
func (s *Store) Read(ctx context.Context, id string, start, count int) ([]Chunk, error) {
	if start < 1 || count < 1 || count > maxPageSize {
		return nil, errors.New("invalid chunk range")
	}
	item, err := s.content.Find(ctx, Kind, id)
	if errors.Is(err, content.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read result: %w", err)
	}
	chunks, err := s.content.Read(ctx, item.ID, start, count)
	if err != nil {
		return nil, fmt.Errorf("read chunks: %w", err)
	}
	out := make([]Chunk, len(chunks))
	for i, c := range chunks {
		out[i] = Chunk{ResultID: id, Number: c.Number, Text: c.Text}
	}
	return out, nil
}

// Search treats words as literal terms and returns a bounded page of chunks
// from every result, best match first.
func (s *Store) Search(ctx context.Context, query string, offset, limit int) ([]Chunk, error) {
	return s.search(ctx, query, offset, limit, content.Scope{Everywhere: true})
}

// SearchOrigin searches uploaded document results or other results, applying
// the origin filter before the requested page is selected.
func (s *Store) SearchOrigin(ctx context.Context, query string, offset, limit int, upload bool) ([]Chunk, error) {
	return s.search(ctx, query, offset, limit, content.Scope{
		Everywhere: true, ResultTaskPrefix: UploadTaskPrefix, ExcludeResultTaskPrefix: !upload,
	})
}

// search validates and runs a keyword search within the requested scope.
func (s *Store) search(ctx context.Context, query string, offset, limit int, scope content.Scope) ([]Chunk, error) {
	if !utf8.ValidString(query) || len(query) > maxSearchBytes || offset < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid search query or limit")
	}
	if len(strings.Fields(query)) == 0 {
		return nil, errors.New("search query is empty")
	}
	hits, err := s.content.Search(ctx, query, scope, []string{Kind}, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("search chunks: %w", err)
	}
	out := make([]Chunk, len(hits))
	for i, h := range hits {
		out[i] = Chunk{ResultID: h.Item.Ref, Number: h.Number, Text: h.Text}
	}
	return out, nil
}
