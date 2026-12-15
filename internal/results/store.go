// Package results stores bounded worker output and makes its chunks searchable.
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
	"falco/internal/storage"
)

const (
	// DefaultChunkBytes is an approximate starting size, not a token count.
	DefaultChunkBytes = 8000
	// DefaultMaxBytes limits the text retained for one result.
	DefaultMaxBytes = 4 << 20
	maxResultBytes  = 16 << 20
	maxChunkBytes   = 64 << 10
	maxChunks       = 8192
	maxSearchBytes  = 1024
	maxPageSize     = 100
)

// ErrNotFound means the requested result does not exist.
var ErrNotFound = errors.New("result not found")

// Limits bounds stored content and the size of each searchable chunk.
type Limits struct {
	ChunkBytes int
	MaxBytes   int
}

// Store manages one SQLite database and its result index.
type Store struct {
	db     *sql.DB
	mu     sync.RWMutex // guards limits, which can change while the app runs
	limits Limits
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
	return &Store{db: db, limits: limits}, nil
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
	if strings.TrimSpace(in.TaskID) == "" || !utf8.ValidString(in.Text) || !utf8.ValidString(in.TaskID) || !utf8.ValidString(in.Tool) || len(in.TaskID) > 1024 || len(in.Tool) > 1024 {
		return Result{}, errors.New("invalid result input")
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Result{}, fmt.Errorf("generate result ID: %w", err)
	}
	text := in.Text
	limits := s.currentLimits()
	truncated := in.Truncated || len(text) > limits.MaxBytes
	if len(text) > limits.MaxBytes {
		text = text[:limits.MaxBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	media, err := artifacts.Prepare(in.Media)
	if err != nil {
		return Result{}, fmt.Errorf("check media: %w", err)
	}
	if len(media) > 0 {
		text += mediaNote(media)
	}
	chunks, err := split(text, limits.ChunkBytes)
	if err != nil {
		return Result{}, err
	}
	result := Result{
		ID: hex.EncodeToString(idBytes), TaskID: in.TaskID, Tool: in.Tool,
		CreatedAt: time.Now().UTC(), Bytes: len(text), ChunkCount: len(chunks),
		Incomplete: in.Incomplete || truncated, Truncated: truncated,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, fmt.Errorf("begin save: %w", err)
	}
	defer tx.Rollback()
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
	for i, chunk := range chunks {
		if _, err := tx.ExecContext(ctx, "INSERT INTO result_chunks(result_id, number, content) VALUES (?, ?, ?)", result.ID, i+1, chunk); err != nil {
			return Result{}, fmt.Errorf("save result chunk: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Result{}, fmt.Errorf("commit result: %w", err)
	}
	for _, m := range media {
		result.Artifacts = append(result.Artifacts, m.Meta)
	}
	return result, nil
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

// split prefers line boundaries while keeping UTF-8 characters intact.
func split(text string, size int) ([]string, error) {
	var chunks []string
	for len(text) > 0 {
		if len(chunks) == maxChunks {
			return nil, errors.New("result exceeds chunk count limit")
		}
		end := min(len(text), size)
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		if end < len(text) {
			if line := strings.LastIndexByte(text[:end], '\n'); line >= end/2 {
				end = line + 1
			}
		}
		chunks = append(chunks, text[:end])
		text = text[end:]
	}
	return chunks, nil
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

// Read returns a bounded page of chunks, starting at a one-based number.
func (s *Store) Read(ctx context.Context, id string, start, count int) ([]Chunk, error) {
	if start < 1 || count < 1 || count > maxPageSize {
		return nil, errors.New("invalid chunk range")
	}
	if _, err := s.Info(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT result_id, number, content FROM result_chunks
		WHERE result_id = ? AND number >= ? ORDER BY number LIMIT ?`, id, start, count)
	if err != nil {
		return nil, fmt.Errorf("read chunks: %w", err)
	}
	defer rows.Close()
	return scanChunks(rows)
}

// Search treats words as literal FTS terms and returns a bounded page of chunks.
func (s *Store) Search(ctx context.Context, query string, offset, limit int) ([]Chunk, error) {
	if !utf8.ValidString(query) || len(query) > maxSearchBytes || offset < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid search query or limit")
	}
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, errors.New("search query is empty")
	}
	for i, word := range words {
		words[i] = `"` + strings.ReplaceAll(word, `"`, `""`) + `"`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.result_id, c.number, c.content
		FROM result_chunks_fts f JOIN result_chunks c ON c.id = f.rowid
		WHERE result_chunks_fts MATCH ? ORDER BY c.id LIMIT ? OFFSET ?`, strings.Join(words, " AND "), limit, offset)
	if err != nil {
		return nil, fmt.Errorf("search chunks: %w", err)
	}
	defer rows.Close()
	return scanChunks(rows)
}

// scanChunks collects rows and reports both scan and iteration errors.
func scanChunks(rows *sql.Rows) ([]Chunk, error) {
	var chunks []Chunk
	for rows.Next() {
		var chunk Chunk
		if err := rows.Scan(&chunk.ResultID, &chunk.Number, &chunk.Text); err != nil {
			return nil, fmt.Errorf("scan chunk: %w", err)
		}
		chunks = append(chunks, chunk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate chunks: %w", err)
	}
	return chunks, nil
}
