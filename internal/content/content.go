// Package content is Falco's one place for searchable text. Anything the agent
// may later search or read (a worker result, a message, a library file) is
// saved here as an item. Saving cuts the text into chunks in the same
// transaction, so keyword search works at once. The embedding layer adds
// vectors to the chunks in the background; this package keeps the queue state
// but callers never deal with chunks or vectors. Text is data, never an
// instruction. See docs/content.md.
package content

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"
)

// Limits.
const (
	// ChunkBytes is the largest chunk. About 1000 bytes is a few hundred
	// tokens: small enough to embed quickly and to read in pieces.
	ChunkBytes = 1000
	// MaxItemBytes limits one item; longer text is cut and marked truncated.
	MaxItemBytes = 4 << 20
	// HardMaxBytes is the most a caller may ask MaxBytes to allow.
	HardMaxBytes = 16 << 20
	// MinChunkBytes and MaxChunkBytes bound a caller's chunk size.
	MinChunkBytes = 4
	MaxChunkBytes = 64 << 10
	// MaxChunks limits the chunks of one item.
	MaxChunks = 8192
	// MaxPage limits the chunks returned by one read or search.
	MaxPage = 100
	// MaxQueryBytes limits a search query.
	MaxQueryBytes = 1024
	// MaxKinds limits the kinds one search may name.
	MaxKinds = 16
)

// Errors a caller can test with errors.Is.
var (
	// ErrNotFound means no item matches.
	ErrNotFound = errors.New("content item not found")
	// ErrInvalid means an argument is out of range or malformed.
	ErrInvalid = errors.New("invalid content argument")
)

// kindPattern allows short lower-case names such as "result" or "plugin.notes".
var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// reservedKinds are kinds only the application may write, through SaveBundled:
// bundled assets such as the help center. Save refuses them so no user, model
// or plugin path can create them.
var reservedKinds = map[string]bool{
	"help": true,
}

// Item says where a piece of text came from and who may see it.
type Item struct {
	// Kind names the source, for example "result". Ref identifies the text
	// within that source. Saving the same pair again replaces the old text.
	Kind, Ref string
	// Workspace is empty for global content. Thread is optional.
	Workspace, Thread string
	// Title is a short label shown with search hits.
	Title string
}

// Info describes a stored item without its text.
type Info struct {
	ID         int64
	Item       Item
	Bytes      int
	ChunkCount int
	// Truncated is true when the text was cut at MaxItemBytes.
	Truncated bool
	CreatedAt time.Time
}

// Chunk is one numbered piece of an item.
type Chunk struct {
	ItemID int64
	Number int
	Text   string
}

// Store reads and writes content in a SQLite database opened by
// internal/storage, which owns the schema.
type Store struct {
	db *sql.DB
}

// New returns a Store on an open database that has been migrated.
func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// check validates an item before it is stored or searched.
func (it Item) check() error {
	if !kindPattern.MatchString(it.Kind) || it.Ref == "" || len(it.Ref) > 1024 || len(it.Workspace) > 128 ||
		len(it.Thread) > 128 || len(it.Title) > 512 ||
		!utf8.ValidString(it.Ref) || !utf8.ValidString(it.Workspace) || !utf8.ValidString(it.Thread) || !utf8.ValidString(it.Title) {
		return fmt.Errorf("%w: item", ErrInvalid)
	}
	return nil
}

// Options tunes one save. Zero values mean the package defaults.
type Options struct {
	// ChunkBytes is the largest chunk. Smaller chunks suit search, larger ones
	// suit reading; it is the user's chunk-size setting for worker results.
	ChunkBytes int
	// MaxBytes is where longer text is cut. It cannot exceed HardMaxBytes.
	MaxBytes int
}

// Save stores an item's text as chunks, replacing any item with the same kind
// and ref, in one transaction. Reserved kinds (bundled assets) are refused;
// use SaveBundled for those.
func (s *Store) Save(ctx context.Context, it Item, text string) (Info, error) {
	if reservedKinds[it.Kind] {
		return Info{}, fmt.Errorf("%w: kind %q is reserved for bundled content", ErrInvalid, it.Kind)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Info{}, fmt.Errorf("begin save: %w", err)
	}
	defer tx.Rollback()
	info, err := saveTx(ctx, tx, it, text, Options{}, false)
	if err != nil {
		return Info{}, err
	}
	if err := tx.Commit(); err != nil {
		return Info{}, fmt.Errorf("commit save: %w", err)
	}
	return info, nil
}

// SaveBundled stores a bundled application asset (for example a help-center
// file) under a reserved kind, so the embedding queue vectorizes it like any
// other content. Only trusted application assets may reach this method —
// never user, model, third-party plugin or network input; it is not a
// user-facing path. See internal/help.
func (s *Store) SaveBundled(ctx context.Context, it Item, text string) (Info, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Info{}, fmt.Errorf("begin save: %w", err)
	}
	defer tx.Rollback()
	info, err := saveTx(ctx, tx, it, text, Options{}, true)
	if err != nil {
		return Info{}, err
	}
	if err := tx.Commit(); err != nil {
		return Info{}, fmt.Errorf("commit save: %w", err)
	}
	return info, nil
}

// SaveTx does the work of Save inside a transaction the caller owns, so a
// source can save its own rows and its content together or not at all.
func SaveTx(ctx context.Context, tx *sql.Tx, it Item, text string, opt Options) (Info, error) {
	return saveTx(ctx, tx, it, text, opt, false)
}

// saveTx is the shared implementation; allowReserved admits bundled kinds.
func saveTx(ctx context.Context, tx *sql.Tx, it Item, text string, opt Options, allowReserved bool) (Info, error) {
	if err := it.check(); err != nil {
		return Info{}, err
	}
	if reservedKinds[it.Kind] && !allowReserved {
		return Info{}, fmt.Errorf("%w: kind %q is reserved for bundled content", ErrInvalid, it.Kind)
	}
	if !utf8.ValidString(text) {
		return Info{}, fmt.Errorf("%w: text is not valid UTF-8", ErrInvalid)
	}
	size, limit := opt.ChunkBytes, opt.MaxBytes
	if size == 0 {
		size = ChunkBytes
	}
	if limit == 0 {
		limit = MaxItemBytes
	}
	if size < MinChunkBytes || size > MaxChunkBytes || limit < 1 || limit > HardMaxBytes {
		return Info{}, fmt.Errorf("%w: options", ErrInvalid)
	}
	truncated := len(text) > limit
	if truncated {
		end := limit
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	chunks := Split(text, size)
	if len(chunks) > MaxChunks {
		return Info{}, fmt.Errorf("%w: text needs more than %d chunks", ErrInvalid, MaxChunks)
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, it.Kind, it.Ref); err != nil {
		return Info{}, fmt.Errorf("replace item: %w", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO content_items(kind, ref, workspace, thread, title, bytes, chunk_count, truncated, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, it.Kind, it.Ref, it.Workspace, it.Thread, it.Title, len(text), len(chunks), truncated, now.Format(time.RFC3339Nano))
	if err != nil {
		return Info{}, fmt.Errorf("save item: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Info{}, fmt.Errorf("save item: %w", err)
	}
	for i, chunk := range chunks {
		sum := sha256.Sum256([]byte(chunk))
		if _, err := tx.ExecContext(ctx, `INSERT INTO content_chunks(item_id, number, text, hash) VALUES (?, ?, ?, ?)`,
			id, i+1, chunk, hex.EncodeToString(sum[:])); err != nil {
			return Info{}, fmt.Errorf("save chunk: %w", err)
		}
	}
	return Info{ID: id, Item: it, Bytes: len(text), ChunkCount: len(chunks), Truncated: truncated, CreatedAt: now}, nil
}

// Info returns an item's metadata by id.
func (s *Store) Info(ctx context.Context, id int64) (Info, error) {
	return s.info(ctx, `WHERE id = ?`, id)
}

// Find returns an item's metadata by kind and reference.
func (s *Store) Find(ctx context.Context, kind, ref string) (Info, error) {
	return s.info(ctx, `WHERE kind = ? AND ref = ?`, kind, ref)
}

// info runs one metadata query with the given WHERE clause.
func (s *Store) info(ctx context.Context, where string, args ...any) (Info, error) {
	var in Info
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, ref, workspace, thread, title, bytes, chunk_count, truncated, created_at
		FROM content_items `+where, args...).Scan(&in.ID, &in.Item.Kind, &in.Item.Ref, &in.Item.Workspace, &in.Item.Thread,
		&in.Item.Title, &in.Bytes, &in.ChunkCount, &in.Truncated, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, fmt.Errorf("read item: %w", err)
	}
	if in.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return Info{}, fmt.Errorf("parse item time: %w", err)
	}
	return in, nil
}

// Read returns up to count chunks of an item, starting at a one-based number.
// It is how a caller reads a whole item: page through it from chunk 1.
func (s *Store) Read(ctx context.Context, id int64, start, count int) ([]Chunk, error) {
	if start < 1 || count < 1 || count > MaxPage {
		return nil, fmt.Errorf("%w: chunk range", ErrInvalid)
	}
	if _, err := s.Info(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT item_id, number, text FROM content_chunks
		WHERE item_id = ? AND number >= ? ORDER BY number LIMIT ?`, id, start, count)
	if err != nil {
		return nil, fmt.Errorf("read chunks: %w", err)
	}
	defer rows.Close()
	var out []Chunk
	for rows.Next() {
		var c Chunk
		if err := rows.Scan(&c.ItemID, &c.Number, &c.Text); err != nil {
			return nil, fmt.Errorf("scan chunk: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate chunks: %w", err)
	}
	return out, nil
}

// Delete removes an item with its chunks, search entries and vectors. Deleting
// an item that does not exist is not an error.
func (s *Store) Delete(ctx context.Context, kind, ref string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, kind, ref); err != nil {
		return fmt.Errorf("delete item: %w", err)
	}
	return nil
}
