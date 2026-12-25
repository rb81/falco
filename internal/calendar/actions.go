// This file keeps the queue of invitation actions. An agent action that would
// invite someone not yet approved is saved here as "held" and runs by itself
// once every attendee is approved. Each action is claimed with a single
// compare-and-swap UPDATE before it runs, so it can never run twice, and an
// action whose outcome is unknown is marked "uncertain" and never retried.
package calendar

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"falco/internal/approvals"
	"falco/internal/contacts"
)

// States of a stored action.
const (
	StateHeld       = "held"
	StateRunning    = "running"
	StateDone       = "done"
	StateFailed     = "failed"
	StateUncertain  = "uncertain"
	StateBlocked    = "blocked"
	StateExpired    = "expired"
	StateSuperseded = "superseded"
	StateStale      = "stale"
)

// HoldDays is how long a held action waits for approval before it is dropped.
const HoldDays = 30

// maxHeldPerCalendar bounds the actions one calendar can hold.
const maxHeldPerCalendar = 50

// Action is one stored invitation action.
type Action struct {
	ID         int64    `json:"id"`
	InstanceID string   `json:"instance_id"`
	Tool       string   `json:"tool"`
	Args       string   `json:"args"`
	EventKey   string   `json:"event_key,omitempty"`
	Attendees  []string `json:"attendees"`
	State      string   `json:"state"`
	Detail     string   `json:"detail,omitempty"`
	CreatedAt  string   `json:"created_at"`
	ExpiresAt  string   `json:"expires_at"`
	// Summary is a short human description built from the arguments.
	Summary string `json:"summary"`
}

// nowText formats a time for storage.
func nowText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// hold saves an action as held. A newer held action for the same event
// replaces the older one. It returns the new action id.
func (c *Client) hold(ctx context.Context, instanceID, tool string, args []byte, eventKey string, emails []string) (int64, error) {
	list, _ := json.Marshal(emails)
	tx, err := c.opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	if eventKey != "" {
		// A newer action on the same event supersedes the held ones; each
		// superseded action leaves a receipt of that automatic outcome.
		rows, err := tx.QueryContext(ctx, `SELECT id, tool, args_json FROM calendar_actions
			WHERE instance_id = ? AND event_key = ? AND state = 'held'`, instanceID, eventKey)
		if err != nil {
			return 0, err
		}
		var superseded []Action
		for rows.Next() {
			var a Action
			if err := rows.Scan(&a.ID, &a.Tool, &a.Args); err != nil {
				rows.Close()
				return 0, err
			}
			a.Summary = summarize(a.Tool, a.Args)
			superseded = append(superseded, a)
		}
		rows.Close()
		if _, err := tx.ExecContext(ctx, `UPDATE calendar_actions SET state = 'superseded', detail = 'replaced by a newer action on the same event', updated_at = ?
			WHERE instance_id = ? AND event_key = ? AND state = 'held'`, nowText(now), instanceID, eventKey); err != nil {
			return 0, err
		}
		for _, a := range superseded {
			if err := approvals.Record(ctx, tx, approvals.Receipt{
				Kind: approvals.KindCalendar, Source: fmt.Sprintf("calendar_actions:%d", a.ID),
				Summary: a.Summary, RequestedBy: "agent", Decision: approvals.DecisionSuperseded,
				Note: "replaced by a newer action on the same event",
			}); err != nil {
				return 0, err
			}
		}
	}
	var held int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM calendar_actions WHERE instance_id = ? AND state = 'held'`, instanceID).Scan(&held); err != nil {
		return 0, err
	}
	if held >= maxHeldPerCalendar {
		return 0, invalid("too many actions are waiting for contact approval; ask the user to approve or discard some")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO calendar_actions(instance_id, tool, args_json, event_key, attendees_json, state, created_at, updated_at, expires_at)
		VALUES (?, ?, ?, ?, ?, 'held', ?, ?, ?)`, instanceID, tool, string(args), eventKey, string(list),
		nowText(now), nowText(now), nowText(now.AddDate(0, 0, HoldDays)))
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, tx.Commit()
}

// claim moves a held action to running. It reports false when someone else
// claimed it first or it is no longer held.
func (c *Client) claim(ctx context.Context, id int64) (bool, error) {
	res, err := c.opts.DB.ExecContext(ctx, `UPDATE calendar_actions SET state = 'running', updated_at = ? WHERE id = ? AND state = 'held' AND expires_at > ?`,
		nowText(time.Now()), id, nowText(time.Now()))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// finish records the end state of a running action. Only a running action
// changes, so a late finish cannot overwrite a discard.
func (c *Client) finish(ctx context.Context, id int64, state, detail string) error {
	_, err := c.opts.DB.ExecContext(ctx, `UPDATE calendar_actions SET state = ?, detail = ?, updated_at = ? WHERE id = ? AND state = 'running'`,
		state, boundedDetail(detail), nowText(time.Now()), id)
	return err
}

// Discard cancels a held action at the user's request and leaves the receipt.
func (c *Client) Discard(ctx context.Context, instanceID string, id int64) error {
	if c.opts.DB == nil {
		return ErrNotFound
	}
	a, err := c.getAction(ctx, id)
	if err != nil || a.State != StateHeld || a.InstanceID != instanceID {
		return ErrNotFound
	}
	tx, err := c.opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE calendar_actions SET state = 'superseded', detail = 'discarded by the user', updated_at = ?
		WHERE id = ? AND instance_id = ? AND state = 'held'`, nowText(time.Now()), id, instanceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := approvals.Record(ctx, tx, approvals.Receipt{
		Kind: approvals.KindCalendar, Source: fmt.Sprintf("calendar_actions:%d", id),
		Summary: a.Summary, RequestedBy: "agent", Decision: approvals.DecisionDiscarded, Note: "discarded by the user",
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// scanAction reads one action row.
func scanAction(sc interface{ Scan(...any) error }) (Action, error) {
	var a Action
	var list string
	if err := sc.Scan(&a.ID, &a.InstanceID, &a.Tool, &a.Args, &a.EventKey, &list, &a.State, &a.Detail, &a.CreatedAt, &a.ExpiresAt); err != nil {
		return Action{}, err
	}
	_ = json.Unmarshal([]byte(list), &a.Attendees)
	a.Summary = summarize(a.Tool, a.Args)
	return a, nil
}

const actionCols = `id, instance_id, tool, args_json, event_key, attendees_json, state, detail, created_at, expires_at`

// Actions lists the actions of a calendar that are held, then the most recent
// finished ones, newest first.
func (c *Client) Actions(ctx context.Context, instanceID string, limit int) ([]Action, error) {
	if c.opts.DB == nil {
		return []Action{}, nil
	}
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT `+actionCols+` FROM calendar_actions WHERE instance_id = ?
		ORDER BY (state = 'held') DESC, id DESC LIMIT ?`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Action{}
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// heldActions returns every held action, oldest first.
func (c *Client) heldActions(ctx context.Context) ([]Action, error) {
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT `+actionCols+` FROM calendar_actions WHERE state = 'held' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Held lists every held action, oldest first, for the user's approval prompt.
func (c *Client) Held(ctx context.Context) ([]Action, error) {
	if c.opts.DB == nil {
		return []Action{}, nil
	}
	list, err := c.heldActions(ctx)
	if list == nil {
		list = []Action{}
	}
	return list, err
}

// ApproveHeld approves every attendee of a held action that is still pending,
// which releases the action (the contact book calls Release after each
// approval). It never approves a blocked contact.
func (c *Client) ApproveHeld(ctx context.Context, id int64) error {
	if c.opts.DB == nil || c.opts.Contacts == nil {
		return ErrNotFound
	}
	a, err := c.getAction(ctx, id)
	if err != nil || a.State != StateHeld {
		return ErrNotFound
	}
	for _, email := range a.Attendees {
		d, err := c.opts.Contacts.FindDetail(ctx, "email", email)
		switch {
		case errors.Is(err, contacts.ErrNotFound):
			return ErrNotFound
		case err != nil:
			return err
		case d.Status == contacts.Blocked:
			return ErrContactBlocked
		case d.Status == contacts.Pending:
			if err := c.opts.Contacts.SetDetail(ctx, d.ID, contacts.Approved, false); err != nil {
				return err
			}
		}
	}
	// Run it now too, in case every address was already approved. The claim
	// step makes a second run impossible.
	c.Release(ctx, "")
	// The user's approval leaves a receipt; the action's own run records its
	// outcome in the action log.
	return approvals.RecordDB(ctx, c.opts.DB, approvals.Receipt{
		Kind: approvals.KindCalendar, Source: fmt.Sprintf("calendar_actions:%d", id),
		Summary: a.Summary, RequestedBy: "agent", Decision: approvals.DecisionApproved,
	})
}

// getAction loads one action.
func (c *Client) getAction(ctx context.Context, id int64) (Action, error) {
	a, err := scanAction(c.opts.DB.QueryRowContext(ctx, `SELECT `+actionCols+` FROM calendar_actions WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return Action{}, ErrNotFound
	}
	return a, err
}

// summarize describes an action in one line for the settings page.
func summarize(tool, args string) string {
	var v struct {
		Title   string `json:"title"`
		Changes struct {
			Title *string `json:"title"`
		} `json:"changes"`
	}
	_ = json.Unmarshal([]byte(args), &v)
	title := v.Title
	if v.Changes.Title != nil {
		title = *v.Changes.Title
	}
	verb := map[string]string{OpCreateEvent: "Create", OpUpdateEvent: "Change", OpDeleteEvent: "Delete"}[tool]
	if title != "" {
		return verb + " event: " + boundedDetail(title)
	}
	return verb + " event"
}

// Housekeeping ends held actions past their expiry, marks actions that were
// running when the program stopped as uncertain (nobody knows whether they
// finished) and prunes old change records. It is safe to call often.
func (c *Client) Housekeeping(ctx context.Context) error {
	now := nowText(time.Now())
	if _, err := c.opts.DB.ExecContext(ctx, `UPDATE calendar_actions SET state = 'expired', detail = 'not approved within 30 days', updated_at = ?
		WHERE state = 'held' AND expires_at <= ?`, now, now); err != nil {
		return err
	}
	if _, err := c.opts.DB.ExecContext(ctx, `DELETE FROM calendar_changes WHERE created_at < ?`, nowText(time.Now().AddDate(0, 0, -HoldDays))); err != nil {
		return err
	}
	_, err := c.opts.DB.ExecContext(ctx, `DELETE FROM calendar_actions WHERE state NOT IN ('held', 'running') AND updated_at < ?`,
		nowText(time.Now().AddDate(0, 0, -HoldDays)))
	return err
}

// Recover marks actions left running by a stopped program as uncertain. Call
// it once at startup, before anything runs.
func (c *Client) Recover(ctx context.Context) error {
	_, err := c.opts.DB.ExecContext(ctx, `UPDATE calendar_actions SET state = 'uncertain', detail = 'the program stopped while this ran; check the calendar', updated_at = ?
		WHERE state = 'running'`, nowText(time.Now()))
	return err
}
