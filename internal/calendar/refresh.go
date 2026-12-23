// This file keeps each calendar fresh. Every few minutes (5 by default, set per
// calendar) it re-reads the upcoming events, remembers them, and writes down
// what changed behind the user's back: events removed elsewhere, events moved,
// and attendees who accepted or declined. The agent reads those notes with
// list_changes. It also re-checks whether the server sends invitations and
// ends held actions that waited too long. Refreshing only reads: it never
// writes to the calendar server, so a held change is never overwritten.
package calendar

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"falco/internal/plugins"
)

// Refresh window and limits.
const (
	refreshTick      = 30 * time.Second
	refreshAheadDays = 60
	refreshCalendars = 10
	refreshPerCal    = 200
)

// RunRefresh refreshes every calendar when it is due until ctx ends. Call it
// once from the app; it first settles actions a previous run left half done.
func (c *Client) RunRefresh(ctx context.Context) {
	if c.opts.DB == nil {
		return
	}
	_ = c.Recover(ctx)
	c.refreshDue(ctx)
	t := time.NewTicker(refreshTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.refreshDue(ctx)
		}
	}
}

// refreshDue does the housekeeping and refreshes the calendars whose interval has passed.
func (c *Client) refreshDue(ctx context.Context) {
	_ = c.Housekeeping(ctx)
	c.Release(ctx, "")
	insts, err := c.plugins.ListInstances(ctx)
	if err != nil {
		return
	}
	for _, inst := range insts {
		if ctx.Err() != nil {
			return
		}
		if _, err := c.instance(ctx, inst.ID); err != nil || !inst.Enabled {
			continue
		}
		st, err := c.Settings(ctx, inst.ID)
		if err != nil {
			continue
		}
		if last, err := time.Parse(time.RFC3339, st.RefreshedAt); err == nil && time.Since(last) < time.Duration(st.RefreshSeconds)*time.Second {
			continue
		}
		_ = c.RefreshNow(ctx, inst.ID)
	}
}

// RefreshNow re-reads one calendar account now and records the outcome.
func (c *Client) RefreshNow(ctx context.Context, instanceID string) error {
	inst, err := c.instance(ctx, instanceID)
	if err != nil {
		return err
	}
	if !inst.Enabled {
		return ErrDisabled
	}
	_, _, perr := c.probe(ctx, inst)
	err = c.refresh(ctx, inst)
	if err == nil {
		err = perr
	}
	if serr := c.saveRefresh(ctx, instanceID, err); serr != nil && err == nil {
		err = serr
	}
	return err
}

// refresh reads upcoming events, compares them with the last refresh and
// stores them.
func (c *Client) refresh(ctx context.Context, inst plugins.Instance) error {
	var cals struct {
		Calendars []Calendar `json:"calendars"`
	}
	if err := c.call(ctx, inst, OpListCalendars, map[string]any{}, &cals); err != nil {
		return err
	}
	now := time.Now().UTC()
	rs, re := now.Format("20060102T150405Z"), now.AddDate(0, 0, refreshAheadDays).Format("20060102T150405Z")
	fresh := map[string]Event{}
	complete := len(cals.Calendars) <= refreshCalendars
	for i, cal := range cals.Calendars {
		if i >= refreshCalendars {
			break
		}
		cal, err := cleanCalendar(cal)
		if err != nil {
			return err
		}
		var out struct {
			Events    []Event `json:"events"`
			Truncated bool    `json:"truncated"`
		}
		if err := c.call(ctx, inst, OpListEvents, map[string]any{
			"calendar_id": cal.ID, "range_start": rs, "range_end": re, "limit": refreshPerCal}, &out); err != nil {
			return err
		}
		complete = complete && !out.Truncated
		for _, ev := range out.Events {
			if ev, err := cleanEvent(ev); err == nil {
				fresh[ev.ID] = ev
			}
		}
	}
	old, err := c.cachedEvents(ctx, inst.ID)
	if err != nil {
		return err
	}
	st, _ := c.Settings(ctx, inst.ID)
	if st.RefreshedAt != "" {
		c.recordDiffs(ctx, inst.ID, old, fresh, complete, now)
	}
	if complete {
		// Events missing from a complete listing are gone: drop their
		// creation marks so a server that reuses a deleted event's id does
		// not inherit its ownership.
		for id := range old {
			if _, ok := fresh[id]; !ok {
				c.forgetCreated(ctx, inst.ID, id)
			}
		}
	}
	return c.storeCache(ctx, inst.ID, fresh, complete, now)
}

// cachedEvents loads the events remembered by the last refresh.
func (c *Client) cachedEvents(ctx context.Context, instanceID string) (map[string]Event, error) {
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT event_id, event_json FROM calendar_event_cache WHERE instance_id = ?`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Event{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var ev Event
		if json.Unmarshal([]byte(raw), &ev) == nil {
			out[id] = ev
		}
	}
	return out, rows.Err()
}

// storeCache replaces the remembered events. When the listing was incomplete,
// events that were not seen are kept rather than forgotten.
func (c *Client) storeCache(ctx context.Context, instanceID string, fresh map[string]Event, complete bool, now time.Time) error {
	tx, err := c.opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if complete {
		if _, err := tx.ExecContext(ctx, `DELETE FROM calendar_event_cache WHERE instance_id = ?`, instanceID); err != nil {
			return err
		}
	}
	for id, ev := range fresh {
		raw, _ := json.Marshal(ev)
		if _, err := tx.ExecContext(ctx, `INSERT INTO calendar_event_cache(instance_id, event_id, event_json, seen_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(instance_id, event_id) DO UPDATE SET event_json = excluded.event_json, seen_at = excluded.seen_at`,
			instanceID, id, string(raw), nowText(now)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// dropCached forgets one event, so the agent's own change to it is not
// reported back to the agent as a change made elsewhere.
func (c *Client) dropCached(ctx context.Context, instanceID, eventID string) {
	if c.opts.DB != nil {
		_, _ = c.opts.DB.ExecContext(ctx, `DELETE FROM calendar_event_cache WHERE instance_id = ? AND event_id = ?`, instanceID, eventID)
	}
}

// recordDiffs writes a change entry for each difference between two refreshes.
func (c *Client) recordDiffs(ctx context.Context, instanceID string, old, fresh map[string]Event, complete bool, now time.Time) {
	for id, was := range old {
		cur, ok := fresh[id]
		if !ok {
			if end, err := parseTime(was.End); complete && err == nil && end.t.After(now) {
				_ = c.recordChange(ctx, instanceID, "event_removed", id, was.Title, "The event is no longer in the calendar (deleted elsewhere).")
			}
			continue
		}
		if was.Title != cur.Title || was.Start != cur.Start || was.End != cur.End {
			_ = c.recordChange(ctx, instanceID, "event_changed", id, cur.Title,
				fmt.Sprintf("Now %s to %s.", cur.Start, cur.End))
		}
		replies := map[string]string{}
		for _, a := range was.Attendees {
			replies[a.Email] = a.Response
		}
		for _, a := range cur.Attendees {
			if prev, known := replies[a.Email]; known && prev != a.Response && a.Response != "" {
				_ = c.recordChange(ctx, instanceID, "response_changed", id, cur.Title, a.Email+" "+replyWord(a.Response)+".")
			}
		}
	}
}

// replyWord turns a reply code into plain words.
func replyWord(r string) string {
	switch r {
	case "accepted":
		return "accepted"
	case "declined":
		return "declined"
	case "tentative":
		return "replied maybe"
	case "needs_action":
		return "has not replied"
	}
	return "changed their reply"
}

// listChanges returns recent change entries, newest first.
func (c *Client) listChanges(ctx context.Context, inst plugins.Instance, args []byte) (any, error) {
	var in struct {
		Limit int `json:"limit"`
	}
	if err := decodeStrict(args, &in); err != nil || in.Limit < 0 || in.Limit > MaxListLimit {
		return nil, invalid("limit must be between 1 and %d", MaxListLimit)
	}
	if in.Limit == 0 {
		in.Limit = 50
	}
	if c.opts.DB == nil {
		return map[string]any{"changes": []any{}}, nil
	}
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT kind, event_id, title, detail, created_at FROM calendar_changes
		WHERE instance_id = ? ORDER BY id DESC LIMIT ?`, inst.ID, in.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type change struct {
		Kind    string `json:"kind"`
		EventID string `json:"event_id,omitempty"`
		Title   string `json:"title,omitempty"`
		Detail  string `json:"detail,omitempty"`
		At      string `json:"at"`
	}
	out := []change{}
	for rows.Next() {
		var ch change
		if err := rows.Scan(&ch.Kind, &ch.EventID, &ch.Title, &ch.Detail, &ch.At); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return map[string]any{"changes": out}, nil
}
