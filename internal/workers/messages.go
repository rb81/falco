// This file stores ordered guidance and reads worker lifecycle events.
package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AddGuidance queues a bounded message only while the worker is active.
func (s *Store) AddGuidance(ctx context.Context, workerID, content string) (int64, error) {
	if !validText(content, maxGuidanceBytes, true) {
		return 0, errors.New("invalid worker guidance")
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO worker_guidance(worker_id, content, created_at)
		SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM workers WHERE id = ? AND status IN (?, ?))
		AND (SELECT count(*) FROM worker_guidance WHERE worker_id = ? AND delivered = 0) < ?
		RETURNING id`, workerID, content, nowText(), workerID, Queued, Running,
		workerID, maxPendingGuidance).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("queue worker guidance: %w", err)
	}
	return id, nil
}

// PendingGuidance returns the oldest undelivered messages without acknowledging them.
func (s *Store) PendingGuidance(ctx context.Context, workerID string, limit int) ([]Guidance, error) {
	return s.PendingGuidanceAfter(ctx, workerID, 0, limit)
}

// PendingGuidanceAfter pages through undelivered messages without acknowledging them.
func (s *Store) PendingGuidanceAfter(ctx context.Context, workerID string, afterID int64, limit int) ([]Guidance, error) {
	if afterID < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid guidance page")
	}
	if _, err := s.Get(ctx, workerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, content, created_at FROM worker_guidance
		WHERE worker_id = ? AND delivered = 0 AND id > ? ORDER BY id LIMIT ?`, workerID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("read worker guidance: %w", err)
	}
	defer rows.Close()
	var messages []Guidance
	for rows.Next() {
		var message Guidance
		var created string
		if err := rows.Scan(&message.ID, &message.Content, &created); err != nil {
			return nil, fmt.Errorf("scan worker guidance: %w", err)
		}
		message.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse guidance time: %w", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate worker guidance: %w", err)
	}
	return messages, nil
}

// AcknowledgeGuidance records delivery in order after the executor applies a message.
func (s *Store) AcknowledgeGuidance(ctx context.Context, workerID string, id int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE worker_guidance SET delivered = 1
		WHERE id = ? AND worker_id = ? AND delivered = 0
		AND EXISTS (SELECT 1 FROM workers WHERE id = ? AND status = ?)
		AND NOT EXISTS (SELECT 1 FROM worker_guidance earlier
			WHERE earlier.worker_id = ? AND earlier.delivered = 0 AND earlier.id < ?)`,
		id, workerID, workerID, Running, workerID, id)
	if err != nil {
		return fmt.Errorf("acknowledge worker guidance: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count acknowledged guidance: %w", err)
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}

// Events returns a bounded page of lifecycle events after the supplied event ID.
func (s *Store) Events(ctx context.Context, workerID string, afterID int64, limit int) ([]Event, error) {
	if afterID < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid event page")
	}
	if _, err := s.Get(ctx, workerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at, status, detail FROM worker_events
		WHERE worker_id = ? AND id > ? ORDER BY id LIMIT ?`, workerID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("read worker events: %w", err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var event Event
		var created string
		if err := rows.Scan(&event.ID, &created, &event.Status, &event.Detail); err != nil {
			return nil, fmt.Errorf("scan worker event: %w", err)
		}
		event.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse event time: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate worker events: %w", err)
	}
	return events, nil
}
