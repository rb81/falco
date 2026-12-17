// This file keeps the chat agent's thoughts: the reasoning text a model returns
// with a reply. They are stored only for the user to read. They live in their
// own table and are never sent back to the model, never searched, never
// summarised and never embedded. Whether they are shown is a single setting.
package orchestrator

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxThoughtBytes caps one stored thought.
	MaxThoughtBytes = 16 << 10
	// ThoughtRetention is how long a thought is kept.
	ThoughtRetention = 30 * 24 * time.Hour
)

// CleanThought returns the text to store, or "" when it should be dropped:
// empty or not valid UTF-8. Long text is cut at a character boundary.
func CleanThought(text string) string {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) {
		return ""
	}
	if len(text) > MaxThoughtBytes {
		text = text[:MaxThoughtBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// saveThought stores the thought that led to a saved turn and, while writing,
// removes thoughts past their retention. Nothing is stored for empty text. The
// caller ignores the error: a lost thought must never fail a run.
func (l *Loop) saveThought(ctx context.Context, conversationID string, turnID int64, text string) error {
	text = CleanThought(text)
	if text == "" {
		return nil
	}
	now := time.Now().UTC()
	if _, err := l.db.ExecContext(ctx, `DELETE FROM agent_thoughts WHERE created_at < ?`,
		now.Add(-ThoughtRetention).Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("purge thoughts: %w", err)
	}
	if _, err := l.db.ExecContext(ctx, `INSERT INTO agent_thoughts(conversation_id, turn_id, text, created_at)
		VALUES (?, ?, ?, ?)`, conversationID, turnID, text, now.Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("save thought: %w", err)
	}
	return nil
}

// ThoughtsFor returns the stored thoughts of the given turns of one
// conversation, keyed by turn ID. It is for display only.
func ThoughtsFor(ctx context.Context, db *sql.DB, conversationID string, turnIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(turnIDs) == 0 {
		return out, nil
	}
	args := []any{conversationID}
	marks := make([]string, len(turnIDs))
	for i, id := range turnIDs {
		marks[i] = "?"
		args = append(args, id)
	}
	rows, err := db.QueryContext(ctx, `SELECT turn_id, text FROM agent_thoughts
		WHERE conversation_id = ? AND turn_id IN (`+strings.Join(marks, ",")+`) ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read thoughts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, fmt.Errorf("scan thoughts: %w", err)
		}
		out[id] = text
	}
	return out, rows.Err()
}

// DeleteAllThoughts removes every stored thought and returns how many.
func DeleteAllThoughts(ctx context.Context, db *sql.DB) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM agent_thoughts`)
	if err != nil {
		return 0, fmt.Errorf("delete thoughts: %w", err)
	}
	return res.RowsAffected()
}

// ShowThoughts reports whether the user chose to see stored thoughts.
func ShowThoughts(ctx context.Context, db *sql.DB) (bool, error) {
	var on bool
	if err := db.QueryRowContext(ctx, `SELECT show_thoughts FROM thought_prefs WHERE id = 1`).Scan(&on); err != nil {
		return false, fmt.Errorf("read thought setting: %w", err)
	}
	return on, nil
}

// SetShowThoughts saves whether stored thoughts are shown. Storing is not affected.
func SetShowThoughts(ctx context.Context, db *sql.DB, on bool) error {
	if _, err := db.ExecContext(ctx, `UPDATE thought_prefs SET show_thoughts = ? WHERE id = 1`, on); err != nil {
		return fmt.Errorf("save thought setting: %w", err)
	}
	return nil
}
