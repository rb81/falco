// This file finds conversations that have undelivered messages or worker
// completions, so a caller can start a run for them.
package orchestrator

import (
	"context"
	"fmt"
)

// maxPendingConversations bounds one startup or periodic sweep.
const maxPendingConversations = 1000

// HasPending reports whether the conversation has an undelivered inbox message
// or a worker completion that is still waiting for inbox space.
func (l *Loop) HasPending(ctx context.Context, id string) (bool, error) {
	var pending bool
	err := l.db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM inbox_messages WHERE conversation_id = ?1 AND delivered = 0) OR
		EXISTS(SELECT 1 FROM worker_handoffs h JOIN worker_origins o ON o.worker_id = h.worker_id
			WHERE o.conversation_id = ?1 AND h.inbox_id IS NULL)`, id).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("check pending messages: %w", err)
	}
	return pending, nil
}

// PendingConversations lists conversations (up to a fixed bound) that have
// undelivered messages or waiting worker completions.
func (l *Loop) PendingConversations(ctx context.Context) ([]string, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT conversation_id FROM (
		SELECT conversation_id FROM inbox_messages WHERE conversation_id IS NOT NULL AND delivered = 0
		UNION
		SELECT o.conversation_id FROM worker_handoffs h JOIN worker_origins o ON o.worker_id = h.worker_id
			WHERE h.inbox_id IS NULL) ORDER BY conversation_id LIMIT ?`, maxPendingConversations)
	if err != nil {
		return nil, fmt.Errorf("list pending conversations: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan pending conversation: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
