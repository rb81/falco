// Package deletion runs chat deletions as background jobs. A job is a stored
// list of chats; the service removes them one at a time, so a large batch never
// holds a request open, shows progress, and carries on after a crash or restart
// because the list of chats still to do lives in the database. A chat that is
// waiting to be removed is hidden from the chat list at once. See
// docs/chat-deletion.md.
package deletion

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"falco/internal/orchestrator"
	"falco/internal/storage"
)

// ErrNotFound means a chat or a job does not exist.
var ErrNotFound = errors.New("not found")

const (
	// itemTimeout bounds the removal of one chat, so a stuck one cannot stall the rest.
	itemTimeout = 90 * time.Second
	// idleWait is how long the runner sleeps when nothing is pending, as a
	// safety net; starting a job wakes it at once.
	idleWait = 30 * time.Second
	// keepFinished is how long a finished job stays readable.
	keepFinished = 24 * time.Hour
	// maxErrorText bounds the reason stored for a failed chat.
	maxErrorText = 200
)

// Chats is what the service needs to remove a chat: stop its run, then delete it.
type Chats interface {
	Stop(id string) bool
	Delete(ctx context.Context, id string) error
	// Orphans lists leftover items: deleted chats that still have data and
	// finished tasks that belong to no chat. PurgeOrphan removes one item.
	Orphans(ctx context.Context) ([]string, error)
	PurgeOrphan(ctx context.Context, id string) error
}

// Failure is a chat that could not be deleted, with a short reason.
type Failure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// Job is the progress of one deletion. Pending chats are still to do; Done
// counts removed chats and Failed the ones that could not be removed.
type Job struct {
	ID        string    `json:"id"`
	Total     int       `json:"total"`
	Pending   int       `json:"pending"`
	Done      int       `json:"done"`
	Failed    int       `json:"failed"`
	Cancelled int       `json:"cancelled"`
	Failures  []Failure `json:"failures"`
}

// Service stores and runs deletion jobs.
type Service struct {
	db    *sql.DB
	chats Chats
	// onDeleted is told about each removed chat (for example to forget its error banner).
	onDeleted func(id string)
	kick      chan struct{}
}

// New returns a service. onDeleted may be nil.
func New(db *sql.DB, chats Chats, onDeleted func(id string)) *Service {
	return &Service{db: db, chats: chats, onDeleted: onDeleted, kick: make(chan struct{}, 1)}
}

// Start stores a job for the given distinct chats and wakes the runner. If any
// chat does not exist it returns ErrNotFound and stores nothing.
func (s *Service) Start(ctx context.Context, ids []string) (Job, error) {
	return s.start(ctx, ids, true)
}

// CountOrphans reports how many leftover items remain (deleted chats with
// stored data and finished tasks that belong to no chat).
func (s *Service) CountOrphans(ctx context.Context) (int, error) {
	ids, err := s.chats.Orphans(ctx)
	return len(ids), err
}

// StartOrphans stores a job that removes all leftover items. It returns
// ErrNotFound when there is nothing to remove.
func (s *Service) StartOrphans(ctx context.Context) (Job, error) {
	ids, err := s.chats.Orphans(ctx)
	if err != nil {
		return Job{}, err
	}
	if len(ids) == 0 {
		return Job{}, ErrNotFound
	}
	return s.start(ctx, ids, false)
}

// start stores the job. With mustExist it refuses chats that do not exist.
func (s *Service) start(ctx context.Context, ids []string, mustExist bool) (Job, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Job{}, fmt.Errorf("make job id: %w", err)
	}
	id := hex.EncodeToString(raw)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("start deletion: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO deletion_jobs(id, created_at) VALUES (?, ?)`, id, now()); err != nil {
		return Job{}, fmt.Errorf("start deletion: %w", err)
	}
	for _, chat := range ids {
		if mustExist {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, chat).Scan(&exists); err != nil {
				return Job{}, fmt.Errorf("start deletion: %w", err)
			}
			if !exists {
				return Job{}, ErrNotFound
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deletion_items(job_id, conversation_id, state) VALUES (?, ?, 'pending')`, id, chat); err != nil {
			return Job{}, fmt.Errorf("start deletion: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("start deletion: %w", err)
	}
	s.wake()
	return s.Status(ctx, id)
}

// Status reports the progress of one job.
func (s *Service) Status(ctx context.Context, id string) (Job, error) {
	job := Job{ID: id, Failures: []Failure{}}
	rows, err := s.db.QueryContext(ctx, `SELECT state, count(*) FROM deletion_items WHERE job_id = ? GROUP BY state`, id)
	if err != nil {
		return Job{}, fmt.Errorf("read deletion: %w", err)
	}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			rows.Close()
			return Job{}, fmt.Errorf("read deletion: %w", err)
		}
		job.Total += n
		switch state {
		case "pending":
			job.Pending = n
		case "done":
			job.Done = n
		case "failed":
			job.Failed = n
		case "cancelled":
			job.Cancelled = n
		}
	}
	if err := rows.Close(); err != nil {
		return Job{}, fmt.Errorf("read deletion: %w", err)
	}
	if job.Total == 0 {
		return Job{}, ErrNotFound
	}
	if job.Failed > 0 {
		fr, err := s.db.QueryContext(ctx, `SELECT conversation_id, error FROM deletion_items WHERE job_id = ? AND state = 'failed' ORDER BY conversation_id`, id)
		if err != nil {
			return Job{}, fmt.Errorf("read deletion: %w", err)
		}
		for fr.Next() {
			var f Failure
			if err := fr.Scan(&f.ID, &f.Error); err != nil {
				fr.Close()
				return Job{}, fmt.Errorf("read deletion: %w", err)
			}
			job.Failures = append(job.Failures, f)
		}
		if err := fr.Close(); err != nil {
			return Job{}, fmt.Errorf("read deletion: %w", err)
		}
	}
	return job, nil
}

// Active lists the jobs that still have chats to remove, oldest first, so a
// page that was reloaded can show their progress again.
func (s *Service) Active(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT i.job_id FROM deletion_items i JOIN deletion_jobs j ON j.id = i.job_id
		WHERE i.state = 'pending' ORDER BY j.created_at, j.id`)
	if err != nil {
		return nil, fmt.Errorf("list deletions: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list deletions: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("list deletions: %w", err)
	}
	jobs := []Job{}
	for _, id := range ids {
		job, err := s.Status(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// Cancel stops a job from touching the chats it has not reached yet; they
// reappear in the list. A chat already being removed is still removed.
func (s *Service) Cancel(ctx context.Context, id string) (Job, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE deletion_items SET state = 'cancelled' WHERE job_id = ? AND state = 'pending'`, id); err != nil {
		return Job{}, fmt.Errorf("cancel deletion: %w", err)
	}
	return s.Status(ctx, id)
}

// Run removes pending chats until ctx ends. It first picks up whatever a
// previous run left undone, and it forgets old finished jobs.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		s.prune(ctx)
		removed := 0
		for ctx.Err() == nil {
			job, chat, err := s.next(ctx)
			if err != nil {
				log.Printf("deletion: %v", err)
				break
			}
			if chat == "" {
				break
			}
			s.remove(ctx, job, chat)
			removed++
		}
		if removed > 0 && ctx.Err() == nil {
			// Reclaim the space so deleted text does not linger in free pages.
			if err := storage.Compact(ctx, s.db); err != nil {
				log.Printf("deletion: %v", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-s.kick:
		case <-time.After(idleWait):
		}
	}
}

// wake tells the runner there is work, without waiting for it.
func (s *Service) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// next returns the oldest pending chat, or "" when none is left.
func (s *Service) next(ctx context.Context) (job, chat string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT i.job_id, i.conversation_id FROM deletion_items i JOIN deletion_jobs j ON j.id = i.job_id
		WHERE i.state = 'pending' ORDER BY j.created_at, i.job_id, i.conversation_id LIMIT 1`).Scan(&job, &chat)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("find next chat: %w", err)
	}
	return job, chat, nil
}

// remove deletes one chat and records the outcome. A chat that is already gone
// counts as done. If the service is shutting down the chat stays pending.
func (s *Service) remove(ctx context.Context, job, chat string) {
	itemCtx, cancel := context.WithTimeout(ctx, itemTimeout)
	defer cancel()
	s.chats.Stop(chat)
	var err error
	if strings.HasPrefix(chat, orchestrator.WorkerPrefix) {
		// A leftover background task, not a chat.
		err = s.chats.PurgeOrphan(itemCtx, chat)
	} else {
		err = s.chats.Delete(itemCtx, chat)
	}
	if errors.Is(err, orchestrator.ErrConversationNotFound) {
		// The chat is already gone; clear any data it left behind.
		err = s.chats.PurgeOrphan(itemCtx, chat)
	}
	switch {
	case err == nil:
		s.finish(job, chat, "done", "")
		if s.onDeleted != nil {
			s.onDeleted(chat)
		}
	case ctx.Err() != nil:
		// Shutting down: the chat stays pending and is removed on the next start.
	case errors.Is(err, orchestrator.ErrBusy):
		s.finish(job, chat, "failed", "still busy or waiting for your review; try again")
	default:
		log.Printf("deletion: chat %s: %v", chat, err)
		s.finish(job, chat, "failed", "could not be deleted")
	}
}

// finish stores the outcome for one chat. It uses its own context so the
// record is kept even when the run is being shut down.
func (s *Service) finish(job, chat, state, reason string) {
	if len(reason) > maxErrorText {
		reason = reason[:maxErrorText]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `UPDATE deletion_items SET state = ?, error = ? WHERE job_id = ? AND conversation_id = ?`, state, reason, job, chat); err != nil {
		log.Printf("deletion: record %s for chat %s: %v", state, chat, err)
	}
}

// prune forgets jobs that finished long ago.
func (s *Service) prune(ctx context.Context) {
	cutoff := time.Now().UTC().Add(-keepFinished).Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM deletion_jobs WHERE created_at < ?
		AND NOT EXISTS (SELECT 1 FROM deletion_items i WHERE i.job_id = deletion_jobs.id AND i.state = 'pending')`, cutoff); err != nil && ctx.Err() == nil {
		log.Printf("deletion: forget old jobs: %v", err)
	}
}

// now is the current time in the format used by the stored rows.
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
