// This file stores and reads artifact rows. Writes happen inside the caller's
// transaction so a result and its artifacts are saved together or not at all.
package artifacts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// maxList bounds how many artifacts one listing returns.
const maxList = 200

// Insert stores prepared artifacts for a worker's result inside tx and fills
// in each one's worker, result and creation time.
func Insert(ctx context.Context, tx *sql.Tx, workerID, resultID string, items []Prepared) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i := range items {
		m := &items[i].Meta
		m.WorkerID, m.ResultID, m.CreatedAt = workerID, resultID, now
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifacts
			(id, worker_id, result_id, kind, mime, size, sha256, alt, data, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, workerID, resultID, string(m.Kind), m.MIME, m.Size, m.SHA256, m.Alt, items[i].Data, now); err != nil {
			return fmt.Errorf("save artifact: %w", err)
		}
	}
	return nil
}

// Store reads artifacts from the database.
type Store struct{ db *sql.DB }

// NewStore returns a reader over db.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

const metaColumns = `id, worker_id, result_id, kind, mime, size, sha256, alt, created_at`

// scanMeta reads one row of metaColumns.
func scanMeta(row interface{ Scan(...any) error }) (Meta, error) {
	var m Meta
	var kind string
	err := row.Scan(&m.ID, &m.WorkerID, &m.ResultID, &kind, &m.MIME, &m.Size, &m.SHA256, &m.Alt, &m.CreatedAt)
	m.Kind = Kind(kind)
	return m, err
}

// Get returns an artifact's metadata and bytes, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Meta, []byte, error) {
	if !ValidID(id) {
		return Meta{}, nil, ErrNotFound
	}
	var data []byte
	var m Meta
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT `+metaColumns+`, data FROM artifacts WHERE id = ?`, id).
		Scan(&m.ID, &m.WorkerID, &m.ResultID, &kind, &m.MIME, &m.Size, &m.SHA256, &m.Alt, &m.CreatedAt, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Meta{}, nil, ErrNotFound
	}
	if err != nil {
		return Meta{}, nil, fmt.Errorf("read artifact: %w", err)
	}
	m.Kind = Kind(kind)
	return m, data, nil
}

// GetForConversation returns one artifact's metadata and bytes, but only when
// the artifact belongs to a worker started from the conversation. Anything
// else is ErrNotFound, so an agent cannot read another chat's media by id.
func (s *Store) GetForConversation(ctx context.Context, conversationID, id string) (Meta, []byte, error) {
	if !ValidID(id) || conversationID == "" {
		return Meta{}, nil, ErrNotFound
	}
	var data []byte
	var m Meta
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT `+metaColumns+`, data FROM artifacts
		WHERE id = ? AND worker_id IN (SELECT worker_id FROM worker_origins WHERE conversation_id = ?)`, id, conversationID).
		Scan(&m.ID, &m.WorkerID, &m.ResultID, &kind, &m.MIME, &m.Size, &m.SHA256, &m.Alt, &m.CreatedAt, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Meta{}, nil, ErrNotFound
	}
	if err != nil {
		return Meta{}, nil, fmt.Errorf("read artifact: %w", err)
	}
	m.Kind = Kind(kind)
	return m, data, nil
}

// ForWorker lists the artifacts a worker produced, oldest first.
func (s *Store) ForWorker(ctx context.Context, workerID string) ([]Meta, error) {
	return s.list(ctx, `WHERE worker_id = ?`, workerID)
}

// ForConversationDisplay lists artifacts from the chat and its direct Back
// Office origin, if it was delivered with message_user.
func (s *Store) ForConversationDisplay(ctx context.Context, conversationID string) ([]Meta, error) {
	return s.list(ctx, `WHERE worker_id IN (
		SELECT worker_id FROM worker_origins WHERE conversation_id IN (
			SELECT id FROM conversations WHERE id = ?1
			UNION ALL
			SELECT origin_chat_id FROM conversations WHERE id = ?1 AND automated_source = 'back_office'
		))`, conversationID)
}

// list runs one bounded metadata query.
func (s *Store) list(ctx context.Context, where string, arg string) ([]Meta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+metaColumns+` FROM artifacts `+where+` ORDER BY created_at, id LIMIT ?`, arg, maxList)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()
	var out []Meta
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, fmt.Errorf("read artifact: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ForWorkerTx lists a worker's artifacts inside a transaction (used when the
// worker's hand-off message is written).
func ForWorkerTx(ctx context.Context, tx *sql.Tx, workerID string) ([]Meta, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+metaColumns+` FROM artifacts WHERE worker_id = ? ORDER BY created_at, id LIMIT ?`, workerID, MaxPerResult*4)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()
	var out []Meta
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, fmt.Errorf("read artifact: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
