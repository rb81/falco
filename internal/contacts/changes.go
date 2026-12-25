// This file holds the queue of changes an agent asked for. An agent may not
// edit or delete contacts by itself: it files a proposal here, the user sees
// it in the approval dialog or on the Contacts page, and only an approval
// applies it. A proposal that can no longer be applied (the target is gone) is
// marked rejected.
package contacts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/approvals"
)

// Change kinds.
const (
	ActionEdit   = "edit"
	ActionDelete = "delete"
)

// Change states.
const (
	ChangePending  = "pending"
	ChangeApproved = "approved"
	ChangeRejected = "rejected"
)

// Edits lists the fields an edit may change. Addresses, approval status, the
// approver flag and the "me" mark are deliberately missing: only the user
// changes those. Label changes apply to DetailID.
type Edits struct {
	Name  *string `json:"name,omitempty"`
	Notes *string `json:"notes,omitempty"`
	Group *string `json:"group,omitempty"`
	Label *string `json:"label,omitempty"`
}

// Change is one proposal waiting for, or already given, a decision.
type Change struct {
	ID             int64  `json:"id"`
	Action         string `json:"action"`
	PersonID       int64  `json:"person_id"`
	DetailID       int64  `json:"detail_id"`
	Summary        string `json:"summary"`
	Edits          Edits  `json:"edits"`
	Status         string `json:"status"`
	PluginID       string `json:"plugin_id"`
	ConversationID string `json:"conversation_id"`
	CreatedAt      string `json:"created_at"`
	DecidedAt      string `json:"decided_at"`
}

// ChangeInput is what an agent asks for. DetailID is optional: with a delete
// it removes just that detail instead of the person.
type ChangeInput struct {
	Action         string
	PersonID       int64
	DetailID       int64
	Edits          Edits
	PluginID       string
	ConversationID string
}

const changeCols = `id, action, person_id, detail_id, summary, changes_json, status, plugin_id, conversation_id, created_at, decided_at`

// scanChange reads one change row.
func scanChange(sc interface{ Scan(...any) error }) (Change, error) {
	var c Change
	var raw string
	err := sc.Scan(&c.ID, &c.Action, &c.PersonID, &c.DetailID, &c.Summary, &raw, &c.Status, &c.PluginID, &c.ConversationID, &c.CreatedAt, &c.DecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	_ = json.Unmarshal([]byte(raw), &c.Edits)
	return c, nil
}

// Propose files an edit or delete for the user to approve. The input is
// checked now, so the user is never asked about something that cannot work.
// The person marked "me" cannot be deleted by an agent.
func (s *Store) Propose(ctx context.Context, in ChangeInput) (Change, error) {
	p, err := s.GetPerson(ctx, in.PersonID)
	if err != nil {
		return Change{}, err
	}
	var d *Detail
	if in.DetailID != 0 {
		for i := range p.Details {
			if p.Details[i].ID == in.DetailID {
				d = &p.Details[i]
			}
		}
		if d == nil {
			return Change{}, fmt.Errorf("%w: that detail does not belong to that person", ErrNotFound)
		}
	}
	var summary string
	switch in.Action {
	case ActionDelete:
		if d != nil {
			summary = fmt.Sprintf("Delete %s (%s) from %s", d.Identifier, d.IdentifierType, p.Name)
		} else {
			if p.IsMe {
				return Change{}, fmt.Errorf("%w: the user's own entry cannot be deleted by an agent", ErrInvalid)
			}
			summary = "Delete " + p.Name + " and all their contact details"
		}
		in.Edits = Edits{}
	case ActionEdit:
		e := in.Edits
		if e.Name == nil && e.Notes == nil && e.Group == nil && e.Label == nil {
			return Change{}, fmt.Errorf("%w: nothing to change", ErrInvalid)
		}
		if e.Label != nil && d == nil {
			return Change{}, fmt.Errorf("%w: changing a label needs a detail_id", ErrInvalid)
		}
		for _, f := range []struct {
			name string
			v    *string
			max  int
			ml   bool
			req  bool
		}{{"name", e.Name, MaxName, false, true}, {"notes", e.Notes, MaxNotes, true, false}, {"group", e.Group, MaxGroup, false, false}, {"label", e.Label, MaxLabel, false, false}} {
			if f.v == nil {
				continue
			}
			if _, err := checkText(f.name, *f.v, f.max, f.req, f.ml); err != nil {
				return Change{}, err
			}
		}
		summary = "Edit " + p.Name + ":"
		add := func(label string, v *string) {
			if v != nil {
				summary += fmt.Sprintf(" %s → %q;", label, *v)
			}
		}
		add("name", e.Name)
		add("notes", e.Notes)
		add("group", e.Group)
		add("label", e.Label)
	default:
		return Change{}, fmt.Errorf("%w: unknown action", ErrInvalid)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_changes WHERE status = 'pending'`).Scan(&n); err != nil {
		return Change{}, err
	}
	if n >= MaxPendingChanges {
		return Change{}, fmt.Errorf("%w: too many changes are waiting for the user's approval", ErrLimit)
	}
	raw, _ := json.Marshal(in.Edits)
	res, err := s.db.ExecContext(ctx, `INSERT INTO contact_changes(action, person_id, detail_id, summary, changes_json, status, plugin_id, conversation_id, created_at)
		VALUES (?, ?, ?, ?, ?, 'pending', ?, ?, ?)`, in.Action, in.PersonID, in.DetailID, oneLine(summary, 2000), string(raw), in.PluginID, in.ConversationID, now())
	if err != nil {
		return Change{}, err
	}
	id, _ := res.LastInsertId()
	return s.GetChange(ctx, id)
}

// GetChange loads one change.
func (s *Store) GetChange(ctx context.Context, id int64) (Change, error) {
	return scanChange(s.db.QueryRowContext(ctx, `SELECT `+changeCols+` FROM contact_changes WHERE id = ?`, id))
}

// ListChanges returns changes with the given status (all if empty), oldest first.
func (s *Store) ListChanges(ctx context.Context, status string, limit int) ([]Change, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+changeCols+` FROM contact_changes WHERE (? = '' OR status = ?) ORDER BY id LIMIT ?`, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Change{}
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountPendingChanges counts the proposals waiting for the user.
func (s *Store) CountPendingChanges(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_changes WHERE status = 'pending'`).Scan(&n)
	return n, err
}

// decide records the decision and its immutable receipt, only for a change
// that is still pending. The note explains an automatic outcome (the target
// was already gone); a user decision carries none.
func (s *Store) decide(ctx context.Context, id int64, status, note string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE contact_changes SET status = ?, decided_at = ? WHERE id = ? AND status = 'pending'`, status, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	var summary string
	if err := tx.QueryRowContext(ctx, `SELECT summary FROM contact_changes WHERE id = ?`, id).Scan(&summary); err != nil {
		return err
	}
	decision := approvals.DecisionRejected
	if status == ChangeApproved {
		decision = approvals.DecisionApproved
	}
	if err := approvals.Record(ctx, tx, approvals.Receipt{
		Kind: approvals.KindContact, Source: fmt.Sprintf("contact_changes:%d", id),
		Summary: summary, RequestedBy: "agent", Decision: decision, Note: note,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// Reject discards a pending change without applying it.
func (s *Store) Reject(ctx context.Context, id int64) error {
	return s.decide(ctx, id, ChangeRejected, "")
}

// Approve applies a pending change. If its target has gone, the change is
// marked rejected and ErrNotFound is returned.
func (s *Store) Approve(ctx context.Context, id int64) error {
	c, err := s.GetChange(ctx, id)
	if err != nil {
		return err
	}
	if c.Status != ChangePending {
		return ErrNotFound
	}
	err = s.apply(ctx, c)
	if errors.Is(err, ErrNotFound) {
		_ = s.decide(ctx, id, ChangeRejected, "the contact was already gone")
		return err
	}
	if err != nil {
		return err
	}
	return s.decide(ctx, id, ChangeApproved, "")
}

// apply carries out one change.
func (s *Store) apply(ctx context.Context, c Change) error {
	if c.Action == ActionDelete {
		if c.DetailID != 0 {
			return s.DeleteDetail(ctx, c.DetailID)
		}
		p, err := s.GetPerson(ctx, c.PersonID)
		if err != nil {
			return err
		}
		if p.IsMe {
			return fmt.Errorf("%w: the user's own entry cannot be deleted by an agent", ErrInvalid)
		}
		return s.DeletePerson(ctx, c.PersonID)
	}
	if c.Edits.Name != nil || c.Edits.Notes != nil || c.Edits.Group != nil {
		if _, err := s.UpdatePerson(ctx, c.PersonID, PersonUpdate{Name: c.Edits.Name, Notes: c.Edits.Notes, Group: c.Edits.Group}); err != nil {
			return err
		}
	}
	if c.Edits.Label != nil {
		return s.SetLabel(ctx, c.DetailID, *c.Edits.Label)
	}
	return nil
}
