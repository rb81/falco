// This file reports which conversation, if any, created a worker.
package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Origin returns the conversation that created the worker, or an empty string
// for workers created outside a conversation.
func (s *Store) Origin(ctx context.Context, workerID string) (string, error) {
	var conversationID string
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM worker_origins WHERE worker_id = ?`, workerID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read worker origin: %w", err)
	}
	return conversationID, nil
}
