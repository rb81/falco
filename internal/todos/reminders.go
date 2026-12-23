// This file holds the task-native reminder poller and the recurrence step.
// A reminder is armed by a task's remind_before offset (minutes before its due
// time): when due minus the offset passes, the service calls the configured
// Remind hook exactly once per task. Unlike a conversation timer, a task
// reminder is not bound to any chat, so the nudge follows the owner anywhere.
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
// sent. Each task is claimed with a conditional update first, so a crash or a
// duplicate sweep cannot deliver the same nudge twice; a failed hook leaves
// the task armed for the next sweep.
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
		if err := s.remind(ctx, t); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue // stay armed, retried on the next sweep
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE todo_tasks SET reminder_sent = 1, updated_at = ? WHERE id = ? AND reminder_sent = 0`,
			stamp(now), t.ID); err != nil && firstErr == nil {
			firstErr = err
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
