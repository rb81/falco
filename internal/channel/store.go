// This file stores the channel adapter's records: contacts and the message
// log.
//
// Contacts and messages are the user's own history. They are linked to a
// plugin and instance by plain text ids, not by foreign keys, so they stay
// when a plugin is disabled or uninstalled and reappear if it is installed
// again. Nothing here knows how a message is delivered.
package channel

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

	"falco/internal/approvals"
	"falco/internal/contacts"
	"falco/internal/mailindex"
)

// Contact and message states.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusBlocked  = "blocked"

	MsgHeld      = "held"
	MsgSending   = "sending"
	MsgSent      = "sent"
	MsgFailed    = "failed"
	MsgUncertain = "uncertain"
	MsgDiscarded = "discarded"
	// Inbound messages are received (shown to the agent) or quarantined
	// (hidden from every agent until the user decides).
	MsgQuarantined = "quarantined"
	MsgReceived    = "received"
)

// Errors returned by the store.
var (
	ErrNotFound = errors.New("channel: not found")
	// ErrDuplicate means a message with the same idempotency key already exists.
	ErrDuplicate = errors.New("channel: duplicate message")
)

// Recipient is one addressee of a message.
type Recipient struct {
	Name           string `json:"name,omitempty"`
	Identifier     string `json:"identifier"`
	IdentifierType string `json:"identifier_type"`
	Role           string `json:"role"`
}

// Message is one entry of the message log.
type Message struct {
	ID          int64       `json:"id"`
	PluginID    string      `json:"plugin_id"`
	InstanceID  string      `json:"instance_id"`
	Direction   string      `json:"direction"`
	Status      string      `json:"status"`
	Recipients  []Recipient `json:"recipients"`
	Subject     string      `json:"subject"`
	Body        string      `json:"body"`
	Attachments []SendFile  `json:"attachments,omitempty"`
	ThreadID    string      `json:"thread_id,omitempty"`
	ProviderRef string      `json:"provider_ref,omitempty"`
	// ReplyTo is the id of the received message an outgoing message answers (0 for none).
	ReplyTo int64 `json:"reply_to,omitempty"`
	// Auth is the sender check line for received mail (see auth.go); empty when unknown.
	Auth           string `json:"auth,omitempty"`
	IdempotencyKey string `json:"-"`
	Detail         string `json:"detail,omitempty"`
	Verdict        string `json:"verdict,omitempty"`
	// ConversationID is the chat whose agent wrote the message, when known.
	ConversationID string `json:"conversation_id,omitempty"`
	TimerID        int64  `json:"timer_id,omitempty"`
	TimerRunAt     string `json:"timer_run_at,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	// calendar is the calendar part of an invitation mail (method and text).
	// It is passed to the plugin once and is not stored in the log.
	calendar map[string]any
}

// Store reads and writes the message log. Contacts live in the contact book,
// which is shared by every plugin and reachable here as Contacts.
type Store struct {
	db       *sql.DB
	Contacts *contacts.Store
}

// NewStore wraps a database that has the schema installed.
func NewStore(db *sql.DB) *Store { return &Store{db: db, Contacts: contacts.New(db)} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// NewKey makes a random idempotency key.
func NewKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const messageCols = `id, plugin_id, instance_id, direction, status, recipients_json, subject, body, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, auth, created_at, updated_at, attachments_json, COALESCE(timer_id, 0), COALESCE(timer_run_at, '')`

func scanMessage(sc interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var rec, files string
	err := sc.Scan(&m.ID, &m.PluginID, &m.InstanceID, &m.Direction, &m.Status, &rec, &m.Subject, &m.Body, &m.ThreadID, &m.ProviderRef, &m.IdempotencyKey, &m.Detail, &m.Verdict, &m.ConversationID, &m.ReplyTo, &m.Auth, &m.CreatedAt, &m.UpdatedAt, &files, &m.TimerID, &m.TimerRunAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(rec), &m.Recipients); err != nil {
		return m, fmt.Errorf("channel: stored recipients: %w", err)
	}
	if err := json.Unmarshal([]byte(files), &m.Attachments); err != nil {
		return m, fmt.Errorf("channel: stored attachments: %w", err)
	}
	return m, nil
}

// CreateMessage stores a new message and returns its id; a received message is
// indexed for search in the same transaction. A repeated
// idempotency key returns ErrDuplicate, so a retried timer cannot send twice.
func (s *Store) CreateMessage(ctx context.Context, m Message) (int64, error) {
	rec, err := json.Marshal(m.Recipients)
	if err != nil {
		return 0, err
	}
	files, err := json.Marshal(m.Attachments)
	if err != nil {
		return 0, err
	}
	ts := now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var timerID, timerRunAt any
	if m.TimerID != 0 || m.TimerRunAt != "" {
		var count int
		if m.TimerID <= 0 || m.TimerRunAt == "" || m.Direction != "out" {
			return 0, fmt.Errorf("channel: invalid timer occurrence")
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM timers
			WHERE id = ? AND instance_id = ? AND operation = ? AND status = 'running' AND run_at = ?`,
			m.TimerID, m.InstanceID, OpSend, m.TimerRunAt).Scan(&count); err != nil {
			return 0, err
		}
		if count != 1 {
			return 0, fmt.Errorf("channel: timer occurrence is no longer active")
		}
		timerID, timerRunAt = m.TimerID, m.TimerRunAt
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, reply_to, auth, created_at, updated_at, timer_id, timer_run_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.PluginID, m.InstanceID, m.Direction, m.Status, string(rec), m.Subject, m.Body, string(files), m.ThreadID, m.ProviderRef, m.IdempotencyKey, m.Detail, m.Verdict, m.ConversationID, m.ReplyTo, m.Auth, ts, ts, timerID, timerRunAt)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrDuplicate
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := saveFilesTx(ctx, tx, "channel_message_files", "message_id", id, m.Attachments); err != nil {
		return 0, err
	}
	// Accepted mail is indexed in the same transaction as the row.
	if _, err := mailindex.SyncTx(ctx, tx, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// GetMessage loads one message.
func (s *Store) GetMessage(ctx context.Context, id int64) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages WHERE id = ?`, id))
}

// MessageByKey loads a message by idempotency key.
func (s *Store) MessageByKey(ctx context.Context, key string) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages WHERE idempotency_key = ?`, key))
}

// TimerMessage loads one occurrence only when both the timer and account match.
func (s *Store) TimerMessage(ctx context.Context, timerID int64, instanceID, runAt string) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages
		WHERE timer_id = ? AND instance_id = ? AND direction = 'out' AND timer_run_at = ?`,
		timerID, instanceID, runAt))
}

// LatestTimerMessage loads the latest recorded occurrence of one account's timer.
func (s *Store) LatestTimerMessage(ctx context.Context, timerID int64, instanceID string) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages
		WHERE timer_id = ? AND instance_id = ? AND direction = 'out'
		ORDER BY timer_run_at DESC, id DESC LIMIT 1`, timerID, instanceID))
}

// ListMessages returns messages, newest first. Empty filters match everything.
func (s *Store) ListMessages(ctx context.Context, pluginID, status string, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageCols+` FROM channel_messages WHERE (? = '' OR plugin_id = ?) AND (? = '' OR status = ?) ORDER BY id DESC LIMIT ?`,
		pluginID, pluginID, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMessage moves a message to a new status. It only moves a message that is
// currently in one of the allowed states, so two actions cannot both win (for
// example releasing and discarding the same held message).
func (s *Store) SetMessage(ctx context.Context, id int64, from []string, status, providerRef, detail string) error {
	return s.SetMessageReceipt(ctx, id, from, status, providerRef, detail, nil)
}

// SetMessageReceipt moves a message like SetMessage and, when receipt is
// given, appends the approval receipt in the same transaction, so the decision
// and its record commit or fail together.
func (s *Store) SetMessageReceipt(ctx context.Context, id int64, from []string, status, providerRef, detail string, receipt *approvals.Receipt) error {
	if len(detail) > 500 {
		detail = strings.ToValidUTF8(detail[:500], "")
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{status, providerRef, detail, now(), id}
	for _, f := range from {
		args = append(args, f)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE channel_messages SET status = ?, provider_ref = ?, detail = ?, updated_at = ? WHERE id = ? AND status IN (`+marks+`)`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// Releasing a quarantined message indexes it; rejecting one removes it, at once.
	if _, err := mailindex.SyncTx(ctx, tx, id); err != nil {
		return err
	}
	if receipt != nil {
		if err := approvals.Record(ctx, tx, *receipt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecoverSending marks messages left in "sending" (the app stopped mid-send) as
// uncertain. They are never retried automatically, because the message may
// have been delivered.
func (s *Store) RecoverSending(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE channel_messages SET status = 'uncertain', detail = 'Falco stopped while sending; check whether it was delivered.', updated_at = ? WHERE status = 'sending'`, now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Cursor returns where an instance's inbox was last read, or "" if never.
func (s *Store) Cursor(ctx context.Context, instanceID string) (string, error) {
	var c string
	err := s.db.QueryRowContext(ctx, `SELECT cursor FROM channel_cursors WHERE instance_id = ?`, instanceID).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return c, err
}

// SetCursor remembers where an instance's inbox has been read up to.
func (s *Store) SetCursor(ctx context.Context, instanceID, cursor string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_cursors(instance_id, cursor, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET cursor = excluded.cursor, updated_at = excluded.updated_at`, instanceID, cursor, now())
	return err
}

// CountMessages counts messages in one direction and status.
func (s *Store) CountMessages(ctx context.Context, direction, status string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM channel_messages WHERE direction = ? AND status = ?`, direction, status).Scan(&n)
	return n, err
}

// ListReceived returns the received (visible to agents) messages of one
// instance, newest first. Held mail and blocked senders are excluded before paging.
func (s *Store) ListReceived(ctx context.Context, instanceID string, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageCols+` FROM channel_messages m
		WHERE instance_id = ? AND `+mailindex.ReceivedSQL+` ORDER BY id DESC LIMIT ?`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetReceivedMessage applies the same visibility rule as listing and indexing.
func (s *Store) GetReceivedMessage(ctx context.Context, id int64) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+`
		FROM channel_messages m WHERE m.id = ? AND `+mailindex.ReceivedSQL, id))
}

// WorkerConversation returns the conversation a worker was started from, or
// "" when it has none.
func (s *Store) WorkerConversation(ctx context.Context, workerID string) string {
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM worker_origins WHERE worker_id = ?`, workerID).Scan(&id); err != nil {
		return ""
	}
	return id
}
