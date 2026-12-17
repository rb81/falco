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

// Summary describes a conversation or a worker: totals per model, and the size
// of the most recent request, which is how much of the context window is in use.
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
	// Older databases lack the worker column.
	var has int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('model_usage') WHERE name = 'worker_id'`).Scan(&has); err != nil {
		return nil, fmt.Errorf("check usage table: %w", err)
	}
	if has == 0 {
		if _, err := db.ExecContext(ctx, `ALTER TABLE model_usage ADD COLUMN worker_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return nil, fmt.Errorf("add usage worker column: %w", err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS model_usage_worker ON model_usage(worker_id, id)`); err != nil {
		return nil, fmt.Errorf("create usage worker index: %w", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS model_usage_conversation ON model_usage(conversation_id, id)`); err != nil {
		return nil, fmt.Errorf("create usage index: %w", err)
	}
	return &Store{db: db}, nil
}

// Record stores one call. A worker's calls carry the worker ID and the chat
// that started it. conversation may be empty. Failing to record is never worth
// failing the call, so callers may ignore the error.
func (s *Store) Record(ctx context.Context, conversation, worker, model string, input, output int64) error {
	if input < 0 || output < 0 || model == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_usage(conversation_id, worker_id, model, input_tokens, output_tokens, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, conversation, worker, model, input, output, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Conversation returns the totals for one conversation: the agent and all of
// its workers together. The last request size is the agent's own, because
// that is the context the chat is using.
func (s *Store) Conversation(ctx context.Context, id string) (Summary, error) {
	return s.summary(ctx, "conversation_id = ?", "conversation_id = ? AND worker_id = ''", id)
}

// Worker returns the totals and last request size for one worker.
func (s *Store) Worker(ctx context.Context, id string) (Summary, error) {
	return s.summary(ctx, "worker_id = ?", "worker_id = ?", id)
}

// summary totals the rows matching totalWhere per model and reads the most
// recent request among the rows matching lastWhere. Both take one argument.
func (s *Store) summary(ctx context.Context, totalWhere, lastWhere, arg string) (Summary, error) {
	out := Summary{Models: []ModelUse{}}
	rows, err := s.db.QueryContext(ctx, `SELECT model, COUNT(*), SUM(input_tokens), SUM(output_tokens)
		FROM model_usage WHERE `+totalWhere+` GROUP BY model ORDER BY model`, arg)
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
	err = s.db.QueryRowContext(ctx, `SELECT model, input_tokens FROM model_usage WHERE `+lastWhere+` ORDER BY id DESC LIMIT 1`, arg).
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

// ConversationTokens returns the input and output tokens the conversation, its
// agent and its workers have used in total.
func (s *Store) ConversationTokens(ctx context.Context, id string) (int64, error) {
	var total int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM model_usage WHERE conversation_id = ?`, id).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("read usage: %w", err)
	}
	return total, nil
}
