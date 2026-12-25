// Package approvals keeps the immutable receipts of approval decisions: every
// time the owner decides an approval request (a held message, a contact
// change, a Library file, a calendar invitation, a memory) or the system
// closes one on its own (a target already gone, an action superseded), one
// receipt is appended. Receipts are append-only — the database triggers
// refuse updates and deletes — so they can serve later audits. The package
// names no plugin or vendor: kinds are core concepts.
package approvals

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Kinds of approval request a receipt can record.
const (
	KindMessage    = "message"    // a held outgoing message
	KindQuarantine = "quarantine" // an incoming message the guardian flagged
	KindContact    = "contact"    // a change to the contact book
	KindLibrary    = "library"    // a Library file deletion or edit
	KindCalendar   = "calendar"   // a calendar invitation
	KindMemory     = "memory"     // a memory waiting for approval
	KindReading    = "reading"    // a web address the agent asked to read
)

// Decisions a receipt can record.
const (
	DecisionApproved   = "approved"
	DecisionRejected   = "rejected"
	DecisionDiscarded  = "discarded"
	DecisionDeleted    = "deleted"
	DecisionSuperseded = "superseded"
)

// Receipt is one immutable record of one decision.
type Receipt struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	Source      string `json:"source"`       // the originating row, for example "contact_changes:12"
	Summary     string `json:"summary"`      // what was asked, in human words
	RequestedBy string `json:"requested_by"` // who asked: the agent, the guardian
	Decision    string `json:"decision"`
	DecidedAt   string `json:"decided_at"` // RFC3339Nano, UTC
	Note        string `json:"note"`
}

// Record appends one receipt inside the caller's transaction, so the receipt
// and the decision it records commit or fail together.
func Record(ctx context.Context, tx *sql.Tx, r Receipt) error {
	if r.Kind == "" || r.Source == "" || r.Summary == "" || r.RequestedBy == "" || r.Decision == "" {
		return fmt.Errorf("approvals: a receipt needs a kind, source, summary, requester and decision")
	}
	at := r.DecidedAt
	if at == "" {
		at = time.Now().UTC().Format(time.RFC3339Nano)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO approval_receipts(kind, source, summary, requested_by, decision, decided_at, note)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, r.Kind, r.Source, bounded(r.Summary, 2000), bounded(r.RequestedBy, 64),
		r.Decision, at, bounded(r.Note, 2000))
	if err != nil {
		return fmt.Errorf("approvals: record receipt: %w", err)
	}
	return nil
}

// RecordDB appends one receipt in its own transaction, for callers that have
// no transaction of their own.
func RecordDB(ctx context.Context, db *sql.DB, r Receipt) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("approvals: begin receipt: %w", err)
	}
	defer tx.Rollback()
	if err := Record(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// List returns receipts newest first, optionally narrowed to one kind, with
// the total count of matching receipts for paging.
func List(ctx context.Context, db *sql.DB, kind string, limit, offset int) ([]Receipt, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM approval_receipts WHERE (? = '' OR kind = ?)`, kind, kind).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("approvals: count receipts: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT id, kind, source, summary, requested_by, decision, decided_at, note
		FROM approval_receipts WHERE (? = '' OR kind = ?) ORDER BY id DESC LIMIT ? OFFSET ?`, kind, kind, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("approvals: list receipts: %w", err)
	}
	defer rows.Close()
	out := []Receipt{}
	for rows.Next() {
		var r Receipt
		if err := rows.Scan(&r.ID, &r.Kind, &r.Source, &r.Summary, &r.RequestedBy, &r.Decision, &r.DecidedAt, &r.Note); err != nil {
			return nil, 0, fmt.Errorf("approvals: read receipt: %w", err)
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// bounded cuts a string to n bytes without splitting a UTF-8 character.
func bounded(s string, n int) string {
	if len(s) <= n {
		return s
	}
	b := []byte(s[:n])
	for len(b) > 0 && b[len(b)-1]&0xC0 == 0x80 {
		b = b[:len(b)-1]
	}
	return string(b)
}
