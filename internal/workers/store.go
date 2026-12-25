// Package workers stores worker definitions, state transitions and guidance.
package workers

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/storage"
)

const (
	// MaxToolCalls is the absolute ceiling for a worker's selected limit.
	MaxToolCalls = 1000
	// MaxRunSeconds is the absolute ceiling for a worker's selected run time.
	MaxRunSeconds = 86400

	maxGoalBytes         = 4096
	maxInstructionsBytes = 32768
	maxModelBytes        = 256
	maxToolBytes         = 256
	maxTools             = 64
	maxSummaryBytes      = 32768
	maxPageSize          = 100
)

// Status describes the durable state of a worker.
type Status string

const (
	Queued       Status = "queued"
	Running      Status = "running"
	Completed    Status = "completed"
	Stopped      Status = "stopped"
	LimitReached Status = "limit_reached"
	Failed       Status = "failed"
)

// Reason is a non-secret code explaining a failed or limited run.
type Reason string

const (
	Interrupted    Reason = "interrupted"
	ExecutionError Reason = "execution_error"
	TimeLimit      Reason = "time_limit"
	ToolLimit      Reason = "tool_limit"
	LoopGuard      Reason = "loop_guard"
	ContextLimit   Reason = "context_limit"
	OutputLimit    Reason = "output_limit"
)

// ErrNotFound means the worker does not exist.
var ErrNotFound = errors.New("worker not found")

// ErrConflict means the worker state or referenced result disallows the operation.
var ErrConflict = errors.New("worker state or result conflict")

// ErrQueueEmpty means there is no queued worker to claim.
var ErrQueueEmpty = errors.New("worker queue is empty")

// Definition holds the instructions and limits selected when creating a worker.
// An empty Model means the resolver uses the worker role at run time.
type Definition struct {
	Goal         string
	Instructions string
	Model        string
	Tools        []string
	MaxToolCalls int
	MaxSeconds   int
	// Attachments are IDs of the user's files handed to this worker. They are
	// stored when the worker is created and read back with AttachmentIDs.
	Attachments []string
}

// Worker is the stored definition and current lifecycle state.
type Worker struct {
	ID            string
	Definition    Definition
	Status        Status
	StopRequested bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Summary       string
	ResultID      string
	Reason        Reason
}

// Guidance is a message waiting to be acknowledged at a safe execution boundary.
type Guidance struct {
	ID        int64
	Content   string
	CreatedAt time.Time
}

// Event records one state change without capturing model or tool content.
type Event struct {
	ID        int64
	CreatedAt time.Time
	Status    Status
	Detail    string
}

// Store owns a database connection for durable worker operations.
type Store struct {
	db *sql.DB
}

// Open opens the shared database without changing the state of running workers.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := storage.Open(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open worker store: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// DatabasePath identifies the backing file so related stores can be matched.
func (s *Store) DatabasePath(ctx context.Context) (string, error) {
	return storage.DatabasePath(ctx, s.db)
}

// validText checks the byte limit and rejects malformed UTF-8.
func validText(text string, max int, required bool) bool {
	return utf8.ValidString(text) && len(text) <= max && (!required || strings.TrimSpace(text) != "")
}

// validateDefinition rejects worker settings that cannot be safely persisted.
// An empty model name is allowed: the resolver falls back to the worker role.
func validateDefinition(def Definition) error {
	if !validText(def.Goal, maxGoalBytes, true) ||
		!validText(def.Instructions, maxInstructionsBytes, false) ||
		!validText(def.Model, maxModelBytes, false) ||
		def.MaxToolCalls < 1 || def.MaxToolCalls > MaxToolCalls ||
		def.MaxSeconds < 1 || def.MaxSeconds > MaxRunSeconds || len(def.Tools) > maxTools {
		return errors.New("invalid worker definition")
	}
	if len(def.Attachments) > maxAttachments {
		return errors.New("too many worker attachments")
	}
	for _, id := range def.Attachments {
		if !validText(id, 64, true) {
			return errors.New("invalid worker attachment")
		}
	}
	seen := make(map[string]bool, len(def.Tools))
	for _, tool := range def.Tools {
		if !validText(tool, maxToolBytes, true) || seen[tool] {
			return errors.New("invalid or duplicate worker tool")
		}
		seen[tool] = true
	}
	return nil
}

// maxAttachments is the most files one worker can be given.
const maxAttachments = 8

// AttachmentIDs returns the files handed to a worker, in a stable order.
func (s *Store) AttachmentIDs(ctx context.Context, workerID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attachment_id FROM worker_attachments WHERE worker_id = ? ORDER BY attachment_id`, workerID)
	if err != nil {
		return nil, fmt.Errorf("read worker attachments: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan worker attachment: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// HasAttachment reports whether a file was handed to a worker.
func (s *Store) HasAttachment(ctx context.Context, workerID, attachmentID string) bool {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_attachments WHERE worker_id = ? AND attachment_id = ?)`,
		workerID, attachmentID).Scan(&found)
	return err == nil && found
}

// nowText provides a consistent UTC timestamp for stored events.
func nowText() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// Create stores a queued worker and its first event together.
func (s *Store) Create(ctx context.Context, def Definition) (Worker, error) {
	return s.create(ctx, def, "")
}

// CreateForConversation binds the worker to an existing conversation atomically.
func (s *Store) CreateForConversation(ctx context.Context, def Definition, conversationID string) (Worker, error) {
	if conversationID == "" {
		return Worker{}, errors.New("empty originating conversation")
	}
	return s.create(ctx, def, conversationID)
}

// create persists the worker, optional origin and creation event together.
func (s *Store) create(ctx context.Context, def Definition, conversationID string) (Worker, error) {
	if err := validateDefinition(def); err != nil {
		return Worker{}, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return Worker{}, fmt.Errorf("generate worker ID: %w", err)
	}
	tools, err := json.Marshal(def.Tools)
	if err != nil {
		return Worker{}, fmt.Errorf("encode worker tools: %w", err)
	}
	workerID := hex.EncodeToString(id)
	now := nowText()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Worker{}, fmt.Errorf("begin worker creation: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO workers
		(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, workerID, def.Goal, def.Instructions,
		def.Model, string(tools), def.MaxToolCalls, def.MaxSeconds, Queued, now, now)
	if err != nil {
		return Worker{}, fmt.Errorf("create worker: %w", err)
	}
	for _, id := range def.Attachments {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO worker_attachments(worker_id, attachment_id) VALUES (?, ?)`, workerID, id); err != nil {
			return Worker{}, fmt.Errorf("bind worker attachment: %w", err)
		}
	}
	if conversationID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO worker_origins(worker_id, conversation_id) VALUES (?, ?)`, workerID, conversationID); err != nil {
			return Worker{}, fmt.Errorf("bind worker origin: %w", err)
		}
	}
	if err := addEvent(ctx, tx, workerID, Queued, "created", now); err != nil {
		return Worker{}, err
	}
	worker, err := scanWorker(tx.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM workers WHERE id = ?", workerID))
	if err != nil {
		return Worker{}, fmt.Errorf("read created worker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Worker{}, fmt.Errorf("commit worker creation: %w", err)
	}
	return worker, nil
}

// addEvent keeps lifecycle events in the same transaction as their state change.
func addEvent(ctx context.Context, tx *sql.Tx, id string, status Status, detail, now string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_events(worker_id, created_at, status, detail)
		VALUES (?, ?, ?, ?)`, id, now, status, detail); err != nil {
		return fmt.Errorf("record worker event: %w", err)
	}
	return nil
}

const workerColumns = `id, goal, instructions, model, tools, max_tool_calls, max_seconds,
	status, stop_requested, created_at, updated_at, summary, COALESCE(result_id, ''), error`

// rowScanner covers both single-row and multi-row database queries.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanWorker validates stored JSON and timestamps before returning the record.
func scanWorker(row rowScanner) (Worker, error) {
	var w Worker
	var tools, created, updated string
	if err := row.Scan(&w.ID, &w.Definition.Goal, &w.Definition.Instructions,
		&w.Definition.Model, &tools, &w.Definition.MaxToolCalls, &w.Definition.MaxSeconds,
		&w.Status, &w.StopRequested, &created, &updated, &w.Summary, &w.ResultID, &w.Reason); err != nil {
		return Worker{}, err
	}
	if err := json.Unmarshal([]byte(tools), &w.Definition.Tools); err != nil {
		return Worker{}, fmt.Errorf("decode worker tools: %w", err)
	}
	var err error
	if w.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return Worker{}, fmt.Errorf("parse worker creation time: %w", err)
	}
	if w.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return Worker{}, fmt.Errorf("parse worker update time: %w", err)
	}
	return w, nil
}

// Get returns one worker, including its instructions and current state.
func (s *Store) Get(ctx context.Context, id string) (Worker, error) {
	w, err := scanWorker(s.db.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM workers WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Worker{}, ErrNotFound
	}
	if err != nil {
		return Worker{}, fmt.Errorf("read worker: %w", err)
	}
	return w, nil
}

// List returns workers in creation order using a bounded page.
func (s *Store) List(ctx context.Context, offset, limit int) ([]Worker, error) {
	if offset < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid worker page")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+workerColumns+" FROM workers ORDER BY queue_order LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list workers: %w", err)
	}
	defer rows.Close()
	var workers []Worker
	for rows.Next() {
		w, err := scanWorker(rows)
		if err != nil {
			return nil, fmt.Errorf("scan worker: %w", err)
		}
		workers = append(workers, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate workers: %w", err)
	}
	return workers, nil
}

// ClaimNext atomically claims the oldest queued worker for one executor.
func (s *Store) ClaimNext(ctx context.Context) (Worker, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Worker{}, fmt.Errorf("begin worker claim: %w", err)
	}
	defer tx.Rollback()
	now := nowText()
	var id string
	err = tx.QueryRowContext(ctx, `UPDATE workers SET status = ?, updated_at = ?
		WHERE queue_order = (SELECT queue_order FROM workers WHERE status = ? ORDER BY queue_order LIMIT 1)
		RETURNING id`, Running, now, Queued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Worker{}, ErrQueueEmpty
	}
	if err != nil {
		return Worker{}, fmt.Errorf("claim worker: %w", err)
	}
	if err := addEvent(ctx, tx, id, Running, "claimed", now); err != nil {
		return Worker{}, err
	}
	worker, err := scanWorker(tx.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM workers WHERE id = ?", id))
	if err != nil {
		return Worker{}, fmt.Errorf("read claimed worker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Worker{}, fmt.Errorf("commit worker claim: %w", err)
	}
	return worker, nil
}

// RequestStop stops queued work or asks an executor to stop running work.
func (s *Store) RequestStop(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin stop request: %w", err)
	}
	defer tx.Rollback()
	now := nowText()
	var status Status
	err = tx.QueryRowContext(ctx, `UPDATE workers SET
		status = CASE WHEN status = ? THEN ? ELSE status END,
		stop_requested = 1, updated_at = ?
		WHERE id = ? AND status IN (?, ?) AND stop_requested = 0 RETURNING status`,
		Queued, Stopped, now, id, Queued, Running).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("request worker stop: %w", err)
	}
	detail := "stop requested"
	if status == Stopped {
		detail = "stopped before start"
	}
	if err := addEvent(ctx, tx, id, status, detail, now); err != nil {
		return err
	}
	if status == Stopped {
		if err := recordHandoff(ctx, tx, id, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit stop request: %w", err)
	}
	return nil
}

// Finish records a terminal state only after the executor has stopped.
// A pending stop request blocks the completed and limit-reached states, which
// conflict while it stands so a stop is never overwritten by a clean-looking
// record. A failure stays recordable: it hides nothing and safety failures
// must remain durably visible. Only the stopped state requires the request.
func (s *Store) Finish(ctx context.Context, id string, status Status, reason Reason, summary, resultID string) error {
	validReason := (status == Completed && reason == "" && resultID != "" && validText(summary, maxSummaryBytes, true)) ||
		(status == Stopped && reason == "") ||
		(status == Failed && (reason == ExecutionError || reason == Interrupted)) ||
		(status == LimitReached && (reason == TimeLimit || reason == ToolLimit || reason == LoopGuard || reason == ContextLimit || reason == OutputLimit))
	if !validReason || !validText(summary, maxSummaryBytes, false) || !validText(resultID, 128, false) {
		return errors.New("invalid terminal worker state")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin worker finish: %w", err)
	}
	defer tx.Rollback()
	now := nowText()
	var updated string
	err = tx.QueryRowContext(ctx, `UPDATE workers SET status = ?, error = ?, summary = ?,
		result_id = NULLIF(?, ''), updated_at = ?
		WHERE id = ? AND status = ? AND (? != ? OR stop_requested = 1)
		AND (? != ? OR stop_requested = 0)
		AND (? != ? OR stop_requested = 0)
		AND (? = '' OR EXISTS (SELECT 1 FROM results
			WHERE id = ? AND task_id = workers.id AND (? != ? OR incomplete = 0)))
		RETURNING id`, status, reason, summary, resultID, now, id, Running, status, Stopped,
		status, Completed, status, LimitReached, resultID, resultID, status, Completed).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("finish worker: %w", err)
	}
	if err := addEvent(ctx, tx, id, status, string(reason), now); err != nil {
		return err
	}
	if err := recordHandoff(ctx, tx, id, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit worker finish: %w", err)
	}
	return nil
}

// InterruptedSummary is what a worker reports when Falco stopped or restarted
// before it finished. It tells the agent that starting a new worker is safe.
const InterruptedSummary = "Interrupted because Falco was stopped or restarted before the worker finished. Start a new worker if the work is still needed."

// ResumedSummary is what the agent is told when a restart interrupted a worker
// and Falco put it back in the queue to carry on by itself.
const ResumedSummary = "Falco was restarted while this worker was running. It has been put back in the queue and will carry on from its earlier progress; you will get another message when it finishes."

// resumeWindow is how recently a worker must have been cut short by a shutdown
// for startup to carry it on; older ones are left for the agent to decide.
const resumeWindow = 24 * time.Hour

// Recover requeues workers that were running when Falco stopped. Each gets a
// note of its earlier progress and the origin conversation is told, so the
// agent knows the worker did not die.
func (s *Store) Recover(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin worker recovery: %w", err)
	}
	defer tx.Rollback()
	now := nowText()
	rows, err := tx.QueryContext(ctx, `UPDATE workers SET status = ?, error = '', summary = ?, result_id = NULL, updated_at = ?
		WHERE status = ? OR (status = ? AND error = ? AND updated_at > ?) RETURNING id`,
		Queued, ResumedSummary, now, Running, Failed, Interrupted,
		time.Now().UTC().Add(-resumeWindow).Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("recover workers: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan recovered worker: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate recovered workers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close recovered workers: %w", err)
	}
	for _, id := range ids {
		if err := addEvent(ctx, tx, id, Queued, "requeued after restart", now); err != nil {
			return 0, err
		}
		if err := addProgressNote(ctx, tx, id, "Falco was restarted while you were working."); err != nil {
			return 0, err
		}
		if err := recordHandoff(ctx, tx, id, now); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit worker recovery: %w", err)
	}
	return len(ids), nil
}
