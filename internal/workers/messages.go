// This file stores ordered guidance and reads worker lifecycle events.
package workers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"falco/internal/inbox"
)

// AddGuidance queues a bounded message only while the worker is active.
func (s *Store) AddGuidance(ctx context.Context, workerID, content string) (int64, error) {
	if workerID == "" {
		return 0, ErrConflict
	}
	id, err := inbox.Send(ctx, s.db, inbox.Worker(workerID), content)
	if errors.Is(err, inbox.ErrConflict) {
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
	if workerID == "" {
		return nil, ErrNotFound
	}
	messages, err := inbox.Pending(ctx, s.db, inbox.Worker(workerID), afterID, limit)
	if errors.Is(err, inbox.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read worker guidance: %w", err)
	}
	var guidance []Guidance
	for _, message := range messages {
		guidance = append(guidance, Guidance{ID: message.ID, Content: message.Content, CreatedAt: message.CreatedAt})
	}
	return guidance, nil
}

// AcknowledgeGuidance records delivery in order after the executor applies a message.
func (s *Store) AcknowledgeGuidance(ctx context.Context, workerID string, id int64) error {
	if workerID == "" {
		return ErrConflict
	}
	err := inbox.Acknowledge(ctx, s.db, inbox.Worker(workerID), id)
	if errors.Is(err, inbox.ErrConflict) {
		return ErrConflict
	}
	return err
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
