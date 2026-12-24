// This file stores ordered conversation turns and coordinates inbox delivery.
package orchestrator

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/toolcallid"
	"falco/internal/workers"
)

// ErrBusy means another run owns the conversation or recovery is required.
var ErrBusy = errors.New("conversation is busy or requires recovery")

// ErrConversationNotFound means the conversation does not exist.
var ErrConversationNotFound = errors.New("conversation not found")

// ErrUncertain means an operation may have taken effect and needs review.
var ErrUncertain = errors.New("conversation has an uncertain operation")

// errInterrupted asks the loop to reload the inbox before using a model response.
var errInterrupted = errors.New("conversation has pending messages")

// ConversationMessage is a durable message; worker_completion and event content is untrusted.
type ConversationMessage struct {
	ID         int64
	Kind       string
	Content    string
	Name       string
	InboxID    int64
	ToolCallID string
}

// RunStatus describes the current state and most recent run outcome.
type RunStatus struct {
	State   string
	Outcome string
}

// Status returns the durable state of a conversation's most recent run.
func (l *Loop) Status(ctx context.Context, id string) (RunStatus, error) {
	var status RunStatus
	err := l.db.QueryRowContext(ctx, `SELECT COALESCE(r.state, 'idle'), COALESCE(r.outcome, '')
		FROM conversations c LEFT JOIN conversation_runs r ON r.conversation_id = c.id WHERE c.id = ?`, id).
		Scan(&status.State, &status.Outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return RunStatus{}, ErrConversationNotFound
	}
	if err != nil {
		return RunStatus{}, fmt.Errorf("read conversation run status: %w", err)
	}
	return status, nil
}

// History returns a bounded page of durable conversation messages.
func (l *Loop) History(ctx context.Context, id string, after int64, limit int) ([]ConversationMessage, error) {
	if id == "" || after < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("invalid conversation history page")
	}
	var exists bool
	if err := l.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, id).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return nil, ErrConversationNotFound
	}
	rows, err := l.db.QueryContext(ctx, `SELECT id, CASE WHEN name IN ('worker_completion', 'event') AND inbox_id IS NOT NULL
		THEN name ELSE kind END, content, name, COALESCE(inbox_id, 0), tool_call_id
		FROM conversation_turns WHERE conversation_id = ? AND id > ? ORDER BY id LIMIT ?`, id, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read conversation history: %w", err)
	}
	defer rows.Close()
	var messages []ConversationMessage
	for rows.Next() {
		var m ConversationMessage
		if err := rows.Scan(&m.ID, &m.Kind, &m.Content, &m.Name, &m.InboxID, &m.ToolCallID); err != nil {
			return nil, fmt.Errorf("scan conversation history: %w", err)
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

// claim takes a durable exclusive run slot without stealing an existing one.
func (l *Loop) claim(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", errors.New("empty conversation ID")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate run owner: %w", err)
	}
	owner := hex.EncodeToString(raw[:])
	var claimed string
	err := l.db.QueryRowContext(ctx, `INSERT INTO conversation_runs(conversation_id, state, owner, outcome)
		SELECT id, 'running', ?, 'running' FROM conversations WHERE id = ?
		ON CONFLICT(conversation_id) DO UPDATE SET state = 'running', owner = excluded.owner, outcome = 'running'
		WHERE conversation_runs.state = 'idle' RETURNING owner`, owner, id).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := l.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, id).Scan(&exists); err != nil {
			return "", fmt.Errorf("check conversation: %w", err)
		}
		if !exists {
			return "", ErrConversationNotFound
		}
		return "", ErrBusy
	}
	if err != nil {
		return "", fmt.Errorf("claim conversation: %w", err)
	}
	return claimed, nil
}

// release frees the slot only when no operation outcome remains unrecorded.
func (l *Loop) release(ctx context.Context, id, owner, outcome string, allowUncertain bool) error {
	res, err := l.db.ExecContext(ctx, `UPDATE conversation_runs SET state = 'idle', owner = '', outcome = ?
		WHERE conversation_id = ? AND owner = ? AND state = 'running' AND pending_call IS NULL`, outcome, id, owner)
	if err != nil {
		return fmt.Errorf("release conversation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check conversation release: %w", err)
	}
	if n == 1 {
		return nil
	}
	if allowUncertain {
		var uncertain bool
		err := l.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_runs
			WHERE conversation_id = ? AND owner = ? AND state = 'uncertain' AND pending_call IS NULL)`,
			id, owner).Scan(&uncertain)
		if err != nil {
			return fmt.Errorf("check uncertain conversation: %w", err)
		}
		if uncertain {
			return nil
		}
	}
	return ErrBusy
}

// importInbox atomically appends all pending messages and acknowledges them.
func (l *Loop) importInbox(ctx context.Context, id string) (int64, error) {
	return l.importInboxWithBudget(ctx, id, l.config.MaxContextBytes, 0)
}

// importInboxWithBudget checks delivery against the remaining model context.
func (l *Loop) importInboxWithBudget(ctx context.Context, id string, budget, fixedBytes int) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin inbox delivery: %w", err)
	}
	defer tx.Rollback()
	// Serialize the capacity check, delivery and acknowledgement with senders.
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET owner = owner WHERE conversation_id = ?`, id); err != nil {
		return 0, fmt.Errorf("lock inbox delivery: %w", err)
	}
	if err := workers.FlushHandoffs(ctx, tx, id); err != nil {
		return 0, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT count(*)
		FROM inbox_messages WHERE conversation_id = ? AND delivered = 0`, id).Scan(&pending); err != nil {
		return 0, fmt.Errorf("measure inbox: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, inbox_id, created_at)
		SELECT m.conversation_id, 'user', CASE WHEN m.event = 1 THEN 'event' WHEN h.id IS NULL THEN '' ELSE 'worker_completion' END,
			m.content, m.id, m.created_at FROM inbox_messages m
		LEFT JOIN worker_handoffs h ON h.inbox_id = m.id
		WHERE m.conversation_id = ? AND m.delivered = 0 ORDER BY m.id`, id); err != nil {
		return 0, fmt.Errorf("store inbox messages: %w", err)
	}
	if pending > 0 {
		if err := l.admitContext(ctx, tx, id, budget, fixedBytes); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET delivered = 1
		WHERE conversation_id = ? AND delivered = 0`, id); err != nil {
		return 0, fmt.Errorf("acknowledge inbox messages: %w", err)
	}
	if err := workers.FlushHandoffs(ctx, tx, id); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit inbox delivery: %w", err)
	}
	return int64(pending), nil
}

// appendTurnWithBudget admits a new message against the request's remaining context.
func (l *Loop) appendTurnWithBudget(ctx context.Context, tx *sql.Tx, id, kind, name, content, callID string,
	usedCallIDs map[string]struct{}, budget, fixedBytes int) (int64, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, tool_call_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, id, kind, name, content, callID, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("store conversation turn: %w", err)
	}
	turnID, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read conversation turn ID: %w", err)
	}
	if kind == "call" && callID == "" {
		callID = toolcallid.UniqueConversationFallback(turnID, usedCallIDs)
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET tool_call_id = ? WHERE id = ?`, callID, turnID); err != nil {
			return 0, fmt.Errorf("store local tool-call ID: %w", err)
		}
	}
	if err := l.admitContext(ctx, tx, id, budget, fixedBytes); err != nil {
		return 0, err
	}
	return turnID, nil
}

// saveResponse serializes the inbox check with recording an answer or call.
func (l *Loop) saveResponse(ctx context.Context, id, owner, kind, name, content string, precondition error) (int64, error) {
	return l.saveResponseWithCallIDAndBudget(ctx, id, owner, kind, name, content, "", precondition, l.config.MaxContextBytes, 0)
}

// saveResponseWithBudget preserves the inbox write boundary and checks response admission.
func (l *Loop) saveResponseWithBudget(ctx context.Context, id, owner, kind, name, content string, precondition error, budget, fixedBytes int) (int64, error) {
	return l.saveResponseWithCallIDAndBudget(ctx, id, owner, kind, name, content, "", precondition, budget, fixedBytes)
}

// saveResponseWithCallIDAndBudget persists a model response and its provider call ID atomically.
func (l *Loop) saveResponseWithCallIDAndBudget(ctx context.Context, id, owner, kind, name, content, callID string, precondition error, budget, fixedBytes int) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Acquire SQLite's write lock before checking the inbox to serialize senders.
	// Worker completions do not interrupt an in-progress response: they wait for
	// the next run (the waker re-queues the conversation). User and system
	// messages still interrupt, so the owner can always break in.
	res, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET owner = owner
		WHERE conversation_id = ? AND owner = ? AND state = 'running' AND pending_call IS NULL
		AND NOT EXISTS (
			SELECT 1 FROM inbox_messages m
			WHERE m.conversation_id = ? AND m.delivered = 0
			AND NOT EXISTS (SELECT 1 FROM worker_handoffs h WHERE h.inbox_id = m.id))`,
		id, owner, id)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		var owned bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_runs
			WHERE conversation_id = ? AND owner = ? AND state = 'running' AND pending_call IS NULL)`,
			id, owner).Scan(&owned); err != nil {
			return 0, err
		}
		if owned {
			return 0, errInterrupted
		}
		return 0, ErrBusy
	}
	if precondition != nil {
		return 0, precondition
	}
	if kind == "call" {
		if callID != "" && !toolcallid.Valid(callID) {
			return 0, errors.New("invalid tool-call ID")
		}
	} else if callID != "" {
		return 0, errors.New("tool-call ID on a non-call turn")
	}
	usedCallIDs := make(map[string]struct{})
	if kind == "call" {
		_, usedCallIDs, err = conversationCallIDs(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		if callID != "" {
			if _, exists := usedCallIDs[callID]; exists {
				return 0, toolcallid.ErrCollision
			}
		}
	}
	turnID, err := l.appendTurnWithBudget(ctx, tx, id, kind, name, content, callID, usedCallIDs, budget, fixedBytes)
	if err != nil {
		return 0, err
	}
	if kind == "call" {
		result, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET pending_call = ?
			WHERE conversation_id = ? AND owner = ? AND state = 'running' AND pending_call IS NULL`, turnID, id, owner)
		if err != nil {
			return 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n != 1 {
			return 0, ErrBusy
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return turnID, nil
}

// saveResult pairs a call with its outcome and optionally requires review.
func (l *Loop) saveResult(ctx context.Context, id, owner string, callID int64, name, content string, uncertain bool) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var storedCallID string
	if err := tx.QueryRowContext(ctx, `SELECT tool_call_id FROM conversation_turns
		WHERE id = ? AND conversation_id = ? AND kind = 'call' AND name = ?`, callID, id, name).Scan(&storedCallID); err != nil {
		return fmt.Errorf("read operation call ID: %w", err)
	}
	effectiveCallIDs, _, err := conversationCallIDs(ctx, tx, id)
	if err != nil {
		return err
	}
	providerID := effectiveCallIDs[callID]
	if providerID == "" {
		return errors.New("operation call has no usable tool-call ID")
	}
	if storedCallID == "" {
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET tool_call_id = ?
			WHERE id = ? AND conversation_id = ? AND kind = 'call'`, providerID, callID, id); err != nil {
			return fmt.Errorf("store local operation call ID: %w", err)
		}
	}
	// Always record a bounded outcome, even if it fills the next model context.
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, tool_call_id, created_at)
		VALUES (?, 'tool', ?, ?, ?, ?)`, id, name, content, providerID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	state, outcome := "running", "running"
	if uncertain {
		state = "uncertain"
		outcome = "uncertain"
	}
	res, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET pending_call = NULL, state = ?, outcome = ?
		WHERE conversation_id = ? AND owner = ? AND state = 'running' AND pending_call = ?`, state, outcome, id, owner, callID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrBusy
	}
	return tx.Commit()
}

// Recover marks an abandoned run interrupted; call only after its process has stopped.
func (l *Loop) Recover(ctx context.Context, id string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state, name string
	var pending sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT r.state, r.pending_call, COALESCE(t.name, '')
		FROM conversation_runs r LEFT JOIN conversation_turns t ON t.id = r.pending_call
		WHERE r.conversation_id = ?`, id).Scan(&state, &pending, &name)
	if err != nil {
		return fmt.Errorf("read abandoned run: %w", err)
	}
	if state != "running" {
		return ErrBusy
	}
	next, outcome := "idle", "interrupted"
	if pending.Valid {
		effectiveCallIDs, _, err := conversationCallIDs(ctx, tx, id)
		if err != nil {
			return err
		}
		providerID := effectiveCallIDs[pending.Int64]
		if providerID == "" {
			return errors.New("pending call has no usable tool-call ID")
		}
		var storedCallID string
		if err := tx.QueryRowContext(ctx, `SELECT tool_call_id FROM conversation_turns WHERE id = ?`, pending.Int64).Scan(&storedCallID); err != nil {
			return fmt.Errorf("read abandoned call ID: %w", err)
		}
		if storedCallID == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET tool_call_id = ?
				WHERE id = ? AND conversation_id = ? AND kind = 'call'`, providerID, pending.Int64, id); err != nil {
				return err
			}
		}
		// Recovery must work even when the ordinary context budget was exhausted.
		_, err = tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, tool_call_id, created_at)
			VALUES (?, 'tool', ?, 'Operation outcome unknown; review before continuing.', ?, ?)`,
			id, name, providerID, time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		next = "uncertain"
		outcome = "uncertain"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET state = ?, outcome = ?, owner = '', pending_call = NULL
		WHERE conversation_id = ? AND state = 'running'`, next, outcome, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveUncertain records a review and unlocks the conversation without replaying.
func (l *Loop) ResolveUncertain(ctx context.Context, id, note string) error {
	if !utf8.ValidString(note) || len(note) > 8192 || strings.TrimSpace(note) == "" {
		return errors.New("invalid operation review")
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE conversation_runs SET state = 'idle', owner = '', outcome = 'reviewed'
		WHERE conversation_id = ? AND state = 'uncertain'`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrBusy
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, content, created_at)
		VALUES (?, 'review', ?, ?)`, id, note, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	return tx.Commit()
}
