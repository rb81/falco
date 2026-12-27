// Package notices is Falco's system notification service: one table any core
// feature or plugin adapter can insert rows into, and the agent reaches
// through a tool. A notice names its owner (the timer or message it belongs
// to) and the hidden chat created for it, so lifecycles cascade: when the
// owner is resolved or deleted, its notices and hidden chats go too.
//
// Notices are machine-generated events, not conversations. They never appear
// in the chat list, search or memory; the agent sees them only through its
// tool, and a floating notice on the prompt says how many are unseen while
// any are. Viewing marks them seen; with none unseen, nothing shows.
package notices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits.
const (
	MaxOwnerType = 32
	MaxOwnerID   = 128
	MaxChatID    = 128
	MaxTitle     = 200
	MaxBody      = 2000
)

// States.
const (
	StateUnseen = "unseen"
	StateSeen   = "seen"
)

// Errors.
var (
	ErrInvalid  = errors.New("notices: invalid notice")
	ErrNotFound = errors.New("notices: not found")
)

// Notice is one stored system notification.
type Notice struct {
	ID        int64  `json:"id"`
	OwnerType string `json:"owner_type"`
	OwnerID   string `json:"owner_id"`
	ChatID    string `json:"chat_id,omitempty"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	State     string `json:"state"`
	ExpiresAt string `json:"expires_at,omitempty"`
	CreatedAt string `json:"created_at"`
	SeenAt    string `json:"seen_at,omitempty"`
}

// Input describes a new notice. ChatID is the hidden chat created for the
// notice, empty when the owner already has a conversation of its own.
type Input struct {
	OwnerType string
	OwnerID   string
	ChatID    string
	Title     string
	Body      string
}

// Options configures a Service.
type Options struct {
	Now func() time.Time // tests only
}

// Service stores and serves system notices.
type Service struct {
	db  *sql.DB
	now func() time.Time
}

// New creates a Service.
func New(db *sql.DB, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{db: db, now: opts.Now}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

const cols = `id, owner_type, owner_id, chat_id, title, body, state, expires_at, created_at, seen_at`

func scan(sc interface{ Scan(...any) error }) (Notice, error) {
	var n Notice
	err := sc.Scan(&n.ID, &n.OwnerType, &n.OwnerID, &n.ChatID, &n.Title, &n.Body, &n.State, &n.ExpiresAt, &n.CreatedAt, &n.SeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	return n, err
}

// valid checks the bounded fields of a new notice.
func valid(in Input) error {
	if in.OwnerType == "" || len(in.OwnerType) > MaxOwnerType || !utf8.ValidString(in.OwnerType) ||
		in.OwnerID == "" || len(in.OwnerID) > MaxOwnerID || !utf8.ValidString(in.OwnerID) ||
		len(in.ChatID) > MaxChatID || !utf8.ValidString(in.ChatID) {
		return fmt.Errorf("%w: owner", ErrInvalid)
	}
	title := strings.Join(strings.Fields(in.Title), " ")
	if title == "" || len(title) > MaxTitle || !utf8.ValidString(title) {
		return fmt.Errorf("%w: title", ErrInvalid)
	}
	if len(in.Body) > MaxBody || !utf8.ValidString(in.Body) {
		return fmt.Errorf("%w: body", ErrInvalid)
	}
	return nil
}

// Insert stores one unseen notice outside a caller transaction.
func (s *Service) Insert(ctx context.Context, in Input) (Notice, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Notice{}, err
	}
	defer tx.Rollback()
	n, err := s.InsertTx(ctx, tx, in)
	if err != nil {
		return Notice{}, err
	}
	if err := tx.Commit(); err != nil {
		return Notice{}, err
	}
	return n, nil
}

// InsertTx stores one unseen notice inside the caller's transaction, so a
// feature can write its own state change and the notice atomically.
func (s *Service) InsertTx(ctx context.Context, tx *sql.Tx, in Input) (Notice, error) {
	if err := valid(in); err != nil {
		return Notice{}, err
	}
	title := strings.Join(strings.Fields(in.Title), " ")
	ts := stamp(s.now())
	res, err := tx.ExecContext(ctx, `INSERT INTO notices(owner_type, owner_id, chat_id, title, body, state, expires_at, created_at, seen_at)
		VALUES (?, ?, ?, ?, ?, 'unseen', '', ?, '')`,
		in.OwnerType, in.OwnerID, in.ChatID, title, in.Body, ts)
	if err != nil {
		return Notice{}, fmt.Errorf("insert notice: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Notice{}, err
	}
	return Notice{ID: id, OwnerType: in.OwnerType, OwnerID: in.OwnerID, ChatID: in.ChatID,
		Title: title, Body: in.Body, State: StateUnseen, CreatedAt: ts}, nil
}

// View returns the unseen notices, oldest first, and marks exactly those seen
// in the same transaction. With none unseen it returns nothing, so the agent
// can only ever view what is waiting.
func (s *Service) View(ctx context.Context, limit int) ([]Notice, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+cols+` FROM notices WHERE state = 'unseen' ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	var out []Notice
	for rows.Next() {
		n, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	ids := make([]string, len(out))
	args := make([]any, 0, len(out)+1)
	args = append(args, stamp(s.now()))
	for i, n := range out {
		ids[i] = "?"
		args = append(args, n.ID)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notices SET state = 'seen', seen_at = ? WHERE state = 'unseen' AND id IN (`+strings.Join(ids, ",")+`)`, args...); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	seenAt := stamp(s.now())
	for i := range out {
		out[i].State = StateSeen
		out[i].SeenAt = seenAt
	}
	return out, nil
}

// CountUnseen counts the unseen notices, for the floating prompt notice.
func (s *Service) CountUnseen(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM notices WHERE state = 'unseen'`).Scan(&n)
	return n, err
}

// Get loads one notice.
func (s *Service) Get(ctx context.Context, id int64) (Notice, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM notices WHERE id = ?`, id))
}

// SetExpiry archives a notice until the given time: an ignored notice waits
// before its hidden chat is deleted.
func (s *Service) SetExpiry(ctx context.Context, id int64, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE notices SET expires_at = ? WHERE id = ?`, stamp(at), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Expired returns the notices whose expiry has passed, for the janitor.
func (s *Service) Expired(ctx context.Context, now time.Time) ([]Notice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM notices WHERE expires_at <> '' AND expires_at <= ? ORDER BY id`, stamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notice
	for rows.Next() {
		n, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Delete removes one notice.
func (s *Service) Delete(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notices WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteForOwner removes every notice of one owner and returns the chat ids
// recorded on them, so the caller can cascade to the hidden chats.
func (s *Service) DeleteForOwner(ctx context.Context, ownerType, ownerID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id FROM notices WHERE owner_type = ? AND owner_id = ? AND chat_id <> ''`, ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	var chats []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		chats = append(chats, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM notices WHERE owner_type = ? AND owner_id = ?`, ownerType, ownerID); err != nil {
		return nil, err
	}
	return chats, nil
}
