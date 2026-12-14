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

// Contact is a person or account the agent may be allowed to message.
type Contact struct {
	ID             int64  `json:"id"`
	PluginID       string `json:"plugin_id"`
	InstanceID     string `json:"instance_id"`
	IdentifierType string `json:"identifier_type"`
	Identifier     string `json:"identifier"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	IsApprover     bool   `json:"is_approver"`
	Source         string `json:"source"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// Recipient is one addressee of a message.
type Recipient struct {
	Name           string `json:"name,omitempty"`
	Identifier     string `json:"identifier"`
	IdentifierType string `json:"identifier_type"`
	Role           string `json:"role"`
}

// Message is one entry of the message log.
type Message struct {
	ID             int64       `json:"id"`
	PluginID       string      `json:"plugin_id"`
	InstanceID     string      `json:"instance_id"`
	Direction      string      `json:"direction"`
	Status         string      `json:"status"`
	Recipients     []Recipient `json:"recipients"`
	Subject        string      `json:"subject"`
	Body           string      `json:"body"`
	ThreadID       string      `json:"thread_id,omitempty"`
	ProviderRef    string      `json:"provider_ref,omitempty"`
	IdempotencyKey string      `json:"-"`
	Detail         string      `json:"detail,omitempty"`
	Verdict        string      `json:"verdict,omitempty"`
	// ConversationID is the chat whose agent wrote the message, when known.
	ConversationID string `json:"conversation_id,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// Store reads and writes contacts and messages.
type Store struct{ db *sql.DB }

// NewStore wraps a database that has the schema installed.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// NewKey makes a random idempotency key.
func NewKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const contactCols = `id, plugin_id, instance_id, identifier_type, identifier, name, status, is_approver, source, created_at, updated_at`

func scanContact(sc interface{ Scan(...any) error }) (Contact, error) {
	var c Contact
	var approver int
	err := sc.Scan(&c.ID, &c.PluginID, &c.InstanceID, &c.IdentifierType, &c.Identifier, &c.Name, &c.Status, &approver, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	c.IsApprover = approver == 1
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Touch returns the contact for an identifier, creating it when new. A new
// contact starts as pending, so nobody can be messaged until the user says so,
// except contacts the user adds themselves, which start approved. The name is
// filled in when the contact had none; an existing status is never changed.
func (s *Store) Touch(ctx context.Context, pluginID, instanceID, typ, identifier, name, source string) (Contact, bool, error) {
	name = cleanName(name)
	status := StatusPending
	if source == "user" {
		status = StatusApproved
	}
	ts := now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO contacts(plugin_id, instance_id, identifier_type, identifier, name, status, is_approver, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?) ON CONFLICT(plugin_id, identifier_type, identifier) DO NOTHING`,
		pluginID, instanceID, typ, identifier, name, status, source, ts, ts)
	if err != nil {
		return Contact{}, false, err
	}
	created, _ := res.RowsAffected()
	if created == 0 && name != "" {
		if _, err := s.db.ExecContext(ctx, `UPDATE contacts SET name = ?, updated_at = ? WHERE plugin_id = ? AND identifier_type = ? AND identifier = ? AND name = ''`,
			name, ts, pluginID, typ, identifier); err != nil {
			return Contact{}, false, err
		}
	}
	c, err := scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactCols+` FROM contacts WHERE plugin_id = ? AND identifier_type = ? AND identifier = ?`,
		pluginID, typ, identifier))
	return c, created == 1, err
}

// FindContact loads a contact by its address, or returns ErrNotFound.
func (s *Store) FindContact(ctx context.Context, pluginID, typ, identifier string) (Contact, error) {
	return scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactCols+` FROM contacts WHERE plugin_id = ? AND identifier_type = ? AND identifier = ?`,
		pluginID, typ, identifier))
}

// CountPendingInbound counts the unapproved contacts an account made by
// receiving mail.
func (s *Store) CountPendingInbound(ctx context.Context, instanceID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contacts WHERE instance_id = ? AND status = 'pending' AND source = 'inbound'`, instanceID).Scan(&n)
	return n, err
}

// GetContact loads one contact.
func (s *Store) GetContact(ctx context.Context, id int64) (Contact, error) {
	return scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactCols+` FROM contacts WHERE id = ?`, id))
}

// ListContacts returns contacts, newest first. An empty pluginID means all; an
// empty status means every status.
func (s *Store) ListContacts(ctx context.Context, pluginID, status string, limit int) ([]Contact, error) {
	q := `SELECT ` + contactCols + ` FROM contacts WHERE (? = '' OR plugin_id = ?) AND (? = '' OR status = ?) ORDER BY id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, pluginID, pluginID, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Contact{}
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetContact changes a contact's status and approver flag. Only the user does
// this (through the web interface); no agent tool reaches it. A blocked contact
// cannot be an approver.
func (s *Store) SetContact(ctx context.Context, id int64, status string, approver bool) error {
	if status != StatusPending && status != StatusApproved && status != StatusBlocked {
		return fmt.Errorf("channel: invalid status %q", status)
	}
	if status != StatusApproved {
		approver = false
	}
	flag := 0
	if approver {
		flag = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE contacts SET status = ?, is_approver = ?, updated_at = ? WHERE id = ?`, status, flag, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteContact removes a contact. Messages already logged keep their copy of
// the address.
func (s *Store) DeleteContact(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM contacts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const messageCols = `id, plugin_id, instance_id, direction, status, recipients_json, subject, body, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, created_at, updated_at`

func scanMessage(sc interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var rec string
	err := sc.Scan(&m.ID, &m.PluginID, &m.InstanceID, &m.Direction, &m.Status, &rec, &m.Subject, &m.Body, &m.ThreadID, &m.ProviderRef, &m.IdempotencyKey, &m.Detail, &m.Verdict, &m.ConversationID, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(rec), &m.Recipients); err != nil {
		return m, fmt.Errorf("channel: stored recipients: %w", err)
	}
	return m, nil
}

// CreateMessage stores a new message and returns its id. A repeated
// idempotency key returns ErrDuplicate, so a retried timer cannot send twice.
func (s *Store) CreateMessage(ctx context.Context, m Message) (int64, error) {
	rec, err := json.Marshal(m.Recipients)
	if err != nil {
		return 0, err
	}
	ts := now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json, thread_id, provider_ref, idempotency_key, detail, verdict, conversation_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, '[]', ?, '', ?, ?, ?, ?, ?, ?)`,
		m.PluginID, m.InstanceID, m.Direction, m.Status, string(rec), m.Subject, m.Body, m.ThreadID, m.IdempotencyKey, m.Detail, m.Verdict, m.ConversationID, ts, ts)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrDuplicate
		}
		return 0, err
	}
	return res.LastInsertId()
}

// GetMessage loads one message.
func (s *Store) GetMessage(ctx context.Context, id int64) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages WHERE id = ?`, id))
}

// MessageByKey loads a message by idempotency key.
func (s *Store) MessageByKey(ctx context.Context, key string) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM channel_messages WHERE idempotency_key = ?`, key))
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
	if len(detail) > 500 {
		detail = strings.ToValidUTF8(detail[:500], "")
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{status, providerRef, detail, now(), id}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE channel_messages SET status = ?, provider_ref = ?, detail = ?, updated_at = ? WHERE id = ? AND status IN (`+marks+`)`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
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

// cleanName trims a display name to a safe single line.
func cleanName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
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
// instance, newest first. Quarantined messages are never returned.
func (s *Store) ListReceived(ctx context.Context, instanceID string, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageCols+` FROM channel_messages
		WHERE instance_id = ? AND direction = 'in' AND status = 'received' ORDER BY id DESC LIMIT ?`, instanceID, limit)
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

// WorkerConversation returns the conversation a worker was started from, or
// "" when it has none.
func (s *Store) WorkerConversation(ctx context.Context, workerID string) string {
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM worker_origins WHERE worker_id = ?`, workerID).Scan(&id); err != nil {
		return ""
	}
	return id
}
