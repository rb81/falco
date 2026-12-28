// Package inbox stores ordered messages for conversations and workers.
package inbox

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
)

const (
	maxMessageBytes = 16384
	// MaxPending bounds undelivered messages per recipient.
	MaxPending = 1000
	maxPage    = 100
)

// ErrNotFound means the requested conversation or worker does not exist.
var ErrNotFound = errors.New("inbox recipient not found")

// ErrConflict means the recipient or message cannot accept the operation.
var ErrConflict = errors.New("inbox state conflict")

// Recipient identifies either a conversation or a worker.
type Recipient struct {
	worker       string
	conversation string
}

// Worker identifies a worker as the recipient of guidance.
func Worker(id string) Recipient { return Recipient{worker: id} }

// Conversation identifies a conversation as the recipient of user messages.
func Conversation(id string) Recipient { return Recipient{conversation: id} }

// Message is a stored message and its delivery state.
type Message struct {
	ID        int64
	Content   string
	CreatedAt time.Time
	Delivered bool
}

// CreateConversation creates an empty conversation with an unpredictable ID.
func CreateConversation(ctx context.Context, db *sql.DB) (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", fmt.Errorf("generate conversation ID: %w", err)
	}
	value := hex.EncodeToString(id)
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(id, created_at) VALUES (?, ?)`,
		value, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return "", fmt.Errorf("create conversation: %w", err)
	}
	return value, nil
}

// CreateConversationTx creates an empty conversation inside the caller's
// transaction, so a feature can create the chat and its own state atomically.
func CreateConversationTx(ctx context.Context, tx *sql.Tx) (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", fmt.Errorf("generate conversation ID: %w", err)
	}
	value := hex.EncodeToString(id)
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversations(id, created_at) VALUES (?, ?)`,
		value, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return "", fmt.Errorf("create conversation: %w", err)
	}
	return value, nil
}

// values validates a recipient and returns nullable IDs for database queries.
func (r Recipient) values() (any, any, error) {
	if (r.worker == "") == (r.conversation == "") {
		return nil, nil, errors.New("invalid inbox recipient")
	}
	if r.worker != "" {
		return r.worker, nil, nil
	}
	return nil, r.conversation, nil
}

// Send queues a bounded message if its recipient can accept it.
func Send(ctx context.Context, db *sql.DB, recipient Recipient, content string) (int64, error) {
	return send(ctx, db, recipient, content, false, false)
}

// SendTx queues a user message with any related changes in the caller's transaction.
func SendTx(ctx context.Context, tx *sql.Tx, recipient Recipient, content string) (int64, error) {
	return send(ctx, tx, recipient, content, false, false)
}

// SendSystem queues a note Falco wrote itself, such as an autopilot continue
// note. It is
// shown to the agent like a user message but is marked so that it is never
// taken for the owner speaking.
func SendSystem(ctx context.Context, db *sql.DB, conversation, content string) (int64, error) {
	return send(ctx, db, Conversation(conversation), content, false, true)
}

// SendSystemTx queues a system note within its caller's durable handoff transaction.
func SendSystemTx(ctx context.Context, tx *sql.Tx, conversation, content string) (int64, error) {
	if conversation == "" || !utf8.ValidString(content) || len(content) > maxMessageBytes || strings.TrimSpace(content) == "" {
		return 0, errors.New("invalid inbox message")
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO inbox_messages(conversation_id, content, created_at, event, system)
		SELECT ?, ?, ?, 0, 1 WHERE EXISTS (SELECT 1 FROM conversations WHERE id = ?)
		AND (SELECT count(*) FROM inbox_messages WHERE delivered = 0 AND conversation_id = ?) < ?
		RETURNING id`, conversation, content, time.Now().UTC().Format(time.RFC3339Nano), conversation, conversation, MaxPending).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("queue inbox system message: %w", err)
	}
	return id, nil
}

// SendEvent queues an event for a conversation: something that happened (such
// as a message arriving) rather than something the user typed. The agent
// handles it quietly and speaks up only when there is a reason to.
func SendEvent(ctx context.Context, db *sql.DB, conversation, content string) (int64, error) {
	return send(ctx, db, Conversation(conversation), content, true, false)
}

// SendEventTx queues an event inside the caller's transaction, mirroring
// SendSystemTx for features that write their state and the event atomically.
func SendEventTx(ctx context.Context, tx *sql.Tx, conversation, content string) (int64, error) {
	if conversation == "" || !utf8.ValidString(content) || len(content) > maxMessageBytes || strings.TrimSpace(content) == "" {
		return 0, errors.New("invalid inbox message")
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO inbox_messages(conversation_id, content, created_at, event, system)
		SELECT ?, ?, ?, 1, 0 WHERE EXISTS (SELECT 1 FROM conversations WHERE id = ?)
		AND (SELECT count(*) FROM inbox_messages WHERE delivered = 0 AND conversation_id = ?) < ?
		RETURNING id`, conversation, content, time.Now().UTC().Format(time.RFC3339Nano), conversation, conversation, MaxPending).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("queue inbox event: %w", err)
	}
	return id, nil
}

// send queues a message; event marks it as an event and system as a note
// Falco wrote itself.
func send(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, recipient Recipient, content string, event, system bool) (int64, error) {
	worker, conversation, err := recipient.values()
	if err != nil {
		return 0, err
	}
	if !utf8.ValidString(content) || len(content) > maxMessageBytes || strings.TrimSpace(content) == "" {
		return 0, errors.New("invalid inbox message")
	}
	var id int64
	err = db.QueryRowContext(ctx, `INSERT INTO inbox_messages(worker_id, conversation_id, content, created_at, event, system)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE ((? IS NOT NULL AND EXISTS (SELECT 1 FROM workers WHERE id = ? AND status IN ('queued', 'running')))
			OR (? IS NOT NULL AND EXISTS (SELECT 1 FROM conversations WHERE id = ?)))
		AND (SELECT count(*) FROM inbox_messages WHERE delivered = 0
			AND (worker_id = ? OR conversation_id = ?)) < ?
		RETURNING id`, worker, conversation, content, time.Now().UTC().Format(time.RFC3339Nano), event, system,
		worker, worker, conversation, conversation, worker, conversation, MaxPending).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("queue inbox message: %w", err)
	}
	return id, nil
}

// Pending returns undelivered messages in ID order without acknowledging them.
func Pending(ctx context.Context, db *sql.DB, recipient Recipient, afterID int64, limit int) ([]Message, error) {
	return list(ctx, db, recipient, afterID, limit, true)
}

// History returns delivered and pending messages in ID order.
func History(ctx context.Context, db *sql.DB, recipient Recipient, afterID int64, limit int) ([]Message, error) {
	return list(ctx, db, recipient, afterID, limit, false)
}

// list checks the recipient and reads a bounded page of its messages.
func list(ctx context.Context, db *sql.DB, recipient Recipient, afterID int64, limit int, pending bool) ([]Message, error) {
	worker, conversation, err := recipient.values()
	if err != nil {
		return nil, err
	}
	if afterID < 0 || limit < 1 || limit > maxPage {
		return nil, errors.New("invalid inbox page")
	}
	var exists bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers WHERE id = ?)
		OR EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, worker, conversation).Scan(&exists)
	if err != nil {
		return nil, fmt.Errorf("check inbox recipient: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := db.QueryContext(ctx, `SELECT id, content, created_at, delivered FROM inbox_messages
		WHERE (worker_id = ? OR conversation_id = ?) AND id > ? AND (? = 0 OR delivered = 0)
		ORDER BY id LIMIT ?`, worker, conversation, afterID, pending, limit)
	if err != nil {
		return nil, fmt.Errorf("read inbox messages: %w", err)
	}
	defer rows.Close()
	var messages []Message
	for rows.Next() {
		var m Message
		var created string
		if err := rows.Scan(&m.ID, &m.Content, &created, &m.Delivered); err != nil {
			return nil, fmt.Errorf("scan inbox message: %w", err)
		}
		m.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse inbox message time: %w", err)
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbox messages: %w", err)
	}
	return messages, nil
}

// Acknowledge marks the oldest pending message delivered after it has been applied.
func Acknowledge(ctx context.Context, db *sql.DB, recipient Recipient, id int64) error {
	worker, conversation, err := recipient.values()
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `UPDATE inbox_messages SET delivered = 1
		WHERE id = ? AND delivered = 0 AND (worker_id = ? OR conversation_id = ?)
		AND (worker_id IS NULL OR EXISTS (SELECT 1 FROM workers WHERE id = ? AND status = 'running'))
		AND NOT EXISTS (SELECT 1 FROM inbox_messages earlier WHERE earlier.delivered = 0
			AND (earlier.worker_id = ? OR earlier.conversation_id = ?) AND earlier.id < ?)`,
		id, worker, conversation, worker, worker, conversation, id)
	if err != nil {
		return fmt.Errorf("acknowledge inbox message: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count acknowledged messages: %w", err)
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}
