// This file holds the task-native reminder poller and the recurrence step.
// A reminder is armed by a task's remind_before offset (minutes before its due
// time): when due minus the offset passes, the sweep claims the task with a
// conditional update and then calls the configured Remind hook. Delivery is
// at-most-once across a crash (a crash after the claim but before the hook
// runs loses that one nudge) and at-least-once across a hook error (a hook
// that delivered but returned an error has its claim reset and delivers
// again on a later sweep). Unlike a conversation timer, a task reminder is
// not bound to any chat, so the nudge follows the owner anywhere.
// The recurrence step computes the due time of the next occurrence when a
// recurring task is completed; missed occurrences are skipped, never run late.
package todos

import (
	"context"
	"time"
)

// remindSweep is how often the poller looks for reminders that have come due.
const remindSweep = 30 * time.Second

// Run is the reminder loop. It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	for {
		_ = s.fireReminders(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(remindSweep):
		}
	}
}

// fireReminders delivers every armed reminder whose time has come and marks it
// sent. Each task is claimed with a conditional update BEFORE the hook runs:
// the claim only succeeds while the row still matches what the sweep scanned
// and is still armed, so a concurrent edit that re-arms or reschedules the
// task is never overwritten by a stale mark, and a duplicate sweep cannot
// claim the same task twice. A failed hook disarms its own claim, so the
// task stays armed for the next sweep. Delivery is therefore at-most-once
// across a crash (a crash after the claim but before the hook runs loses that
// one nudge) and at-least-once across a hook error (a hook that delivered but
// returned an error is retried). The claim and the disarm leave updated_at
// alone: a delivered reminder is not a user edit and must not cause a
// spurious version conflict for a caller holding the old version.
func (s *Service) fireReminders(ctx context.Context) error {
	if s.remind == nil {
		return nil
	}
	s.rmu.Lock()
	defer s.rmu.Unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskCols+` FROM todo_tasks
		WHERE reminder_sent = 0 AND remind_before > 0 AND due_at != '' AND archived = 0
		AND status IN ('open', 'in_progress')`)
	if err != nil {
		return err
	}
	var due []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	now := s.now()
	var firstErr error
	for _, t := range due {
		if t.DueAt.IsZero() || now.Before(t.DueAt.Add(-time.Duration(t.RemindBefore)*time.Minute)) {
			continue // not due yet
		}
		// Claim first. The update matches only while the row is unchanged
		// since the scan (same due time and offset) and still armed, so an
		// edit that landed in between makes the claim affect 0 rows and the
		// next sweep re-reads the task instead of firing a stale nudge.
		res, err := s.db.ExecContext(ctx, `UPDATE todo_tasks SET reminder_sent = 1
			WHERE id = ? AND reminder_sent = 0 AND due_at = ? AND remind_before = ?
			AND archived = 0 AND status IN ('open', 'in_progress')`,
			t.ID, stamp(t.DueAt), t.RemindBefore)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // edited or already claimed since the scan
		}
		if err := s.remind(ctx, t); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			// Delivery failed: undo this sweep's own claim so the next sweep
			// retries. The reset matches only a row still marked sent, so a
			// concurrent re-arm (which already left it armed) is never
			// clobbered.
			if _, rerr := s.db.ExecContext(ctx, `UPDATE todo_tasks SET reminder_sent = 0 WHERE id = ? AND reminder_sent = 1`, t.ID); rerr != nil && firstErr == nil {
				firstErr = rerr
			}
			continue // stay armed, retried on the next sweep
		}
	}
	return firstErr
}

// advanceDue returns the due time of the next occurrence of a recurring task:
// the due time advanced by one rule step in the task's zone, repeated while the
// result is not after now, so occurrences missed while the task sat unfinished
// are skipped. A task without a due time stays without one.
func advanceDue(due time.Time, zone, recurrence string, now time.Time) time.Time {
	if due.IsZero() {
		return time.Time{}
	}
	loc := time.UTC
	if l, err := time.LoadLocation(zone); zone != "" && err == nil {
		loc = l
	}
	step := func(t time.Time) time.Time {
		switch recurrence {
		case RecurrenceWeekly:
			return t.AddDate(0, 0, 7)
		case RecurrenceMonthly:
			return addMonthClamped(t)
		default: // RecurrenceDaily
			return t.AddDate(0, 0, 1)
		}
	}
	next := step(due.In(loc))
	for !next.After(now) {
		next = step(next)
	}
	return next.UTC()
}

// addMonthClamped adds one calendar month, keeping the day of month when the
// target month has it and clamping to its last day otherwise (Jan 31 becomes
// Feb 28/29, not Mar 3).
func addMonthClamped(t time.Time) time.Time {
	day := t.Day()
	n := t.AddDate(0, 1, 0)
	if n.Day() != day {
		// AddDate overflowed into the following month; day 0 of that month is
		// the last day of the target month.
		n = time.Date(n.Year(), n.Month(), 0, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	}
	return n
}
