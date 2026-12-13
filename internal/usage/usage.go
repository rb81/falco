// Package usage keeps a small ledger of the tokens each model call used, so
// the chat screen can show how full the context is and roughly what a
// conversation cost. The provider's own token counts are stored; prices are
// applied later, when shown. The table is created here (not in the main schema
// migration) because it is optional and only ever added to.
package usage

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Store reads and writes the usage ledger.
type Store struct{ db *sql.DB }

// ModelUse is the total for one model name.
type ModelUse struct {
	Model  string `json:"model"`
	Calls  int64  `json:"calls"`
	Input  int64  `json:"input_tokens"`
	Output int64  `json:"output_tokens"`
}

// Summary describes one conversation: totals per model, and the size of the
// most recent request, which is how much of the context window is in use.
type Summary struct {
	Models    []ModelUse `json:"models"`
	LastModel string     `json:"last_model"`
	LastInput int64      `json:"last_input_tokens"`
}

// New creates the ledger table if needed.
func New(ctx context.Context, db *sql.DB) (*Store, error) {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS model_usage (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		conversation_id TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL,
		input_tokens INTEGER NOT NULL CHECK(input_tokens >= 0),
		output_tokens INTEGER NOT NULL CHECK(output_tokens >= 0),
		created_at TEXT NOT NULL)`)
	if err != nil {
		return nil, fmt.Errorf("create usage table: %w", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS model_usage_conversation ON model_usage(conversation_id, id)`); err != nil {
		return nil, fmt.Errorf("create usage index: %w", err)
	}
	return &Store{db: db}, nil
}

// Record stores one call. conversation may be empty (for example a worker).
// Failing to record is never worth failing the call, so callers may ignore
// the error.
func (s *Store) Record(ctx context.Context, conversation, model string, input, output int64) error {
	if input < 0 || output < 0 || model == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_usage(conversation_id, model, input_tokens, output_tokens, created_at)
		VALUES (?, ?, ?, ?, ?)`, conversation, model, input, output, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Conversation returns the totals for one conversation.
func (s *Store) Conversation(ctx context.Context, id string) (Summary, error) {
	out := Summary{Models: []ModelUse{}}
	rows, err := s.db.QueryContext(ctx, `SELECT model, COUNT(*), SUM(input_tokens), SUM(output_tokens)
		FROM model_usage WHERE conversation_id = ? GROUP BY model ORDER BY model`, id)
	if err != nil {
		return out, fmt.Errorf("read usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m ModelUse
		if err := rows.Scan(&m.Model, &m.Calls, &m.Input, &m.Output); err != nil {
			return out, fmt.Errorf("read usage: %w", err)
		}
		out.Models = append(out.Models, m)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read usage: %w", err)
	}
	err = s.db.QueryRowContext(ctx, `SELECT model, input_tokens FROM model_usage WHERE conversation_id = ? ORDER BY id DESC LIMIT 1`, id).
		Scan(&out.LastModel, &out.LastInput)
	if err != nil && err != sql.ErrNoRows {
		return out, fmt.Errorf("read usage: %w", err)
	}
	return out, nil
}

// Delete removes a conversation's usage rows (when the conversation is deleted).
func (s *Store) Delete(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_usage WHERE conversation_id = ?`, id)
	return err
}
