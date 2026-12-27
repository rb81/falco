// This file records scheduled action outcomes and delivers each one in a
// fresh Back Office chat, without duplicate chats.
package timers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// tracksOutcome asks the adapter whether this operation has delivery outcomes.
func (s *Service) tracksOutcome(t Timer) bool {
	reporter, ok := s.perf.(OutcomeReporter)
	return ok && t.InstanceID != "" && reporter.TracksTimerOutcome(t.Operation)
}

// finishMissed records a late occurrence and its notification in one transaction.
func (s *Service) finishMissed(ctx context.Context, t Timer, now time.Time) bool {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	status, next := StatusMissed, t.RunAt
	if t.EverySeconds > 0 {
		status, next = StatusPending, stamp(nextOccurrence(t, now))
	}
	res, err := tx.ExecContext(ctx, `UPDATE timers SET status=?,run_at=?,detail='',updated_at=?
		WHERE id=? AND status='pending' AND run_at=?`, status, next, stamp(now), t.ID, t.RunAt)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return err == nil
	}
	if err := queueOutcomeTx(ctx, tx, t, Outcome{State: "missed"}); err != nil {
		return false
	}
	if tx.Commit() == nil {
		_ = s.deliverOutcomes(ctx)
		return true
	}
	return false
}

// queueOutcomeTx saves one occurrence's notification alongside its state change.
func queueOutcomeTx(ctx context.Context, tx *sql.Tx, t Timer, outcome Outcome) error {
	if t.ConversationID == "" {
		return nil
	}
	switch outcome.State {
	case "sent", "held", "failed", "uncertain", "missed":
	default:
		return errors.New("invalid timer outcome")
	}
	if outcome.MessageID < 0 {
		return errors.New("invalid timer outcome message")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO timer_outcomes(timer_id,run_at,conversation_id,outcome,message_id)
		SELECT ?,?,?,?,? WHERE EXISTS (SELECT 1 FROM conversations WHERE id=?)
		ON CONFLICT(timer_id,run_at) DO NOTHING`,
		t.ID, t.RunAt, t.ConversationID, outcome.State, outcome.MessageID, t.ConversationID)
	return err
}

// outcomeText builds fixed text from an allow-listed outcome, not message content.
func outcomeText(timerID int64, state string) string {
	switch state {
	case "sent":
		return fmt.Sprintf("[Timer %d] Scheduled message sent. See [Timers](#/timers).", timerID)
	case "held":
		return fmt.Sprintf("[Timer %d] Scheduled message held for approval. See [Review](#/review) and [Timers](#/timers).", timerID)
	case "failed":
		return fmt.Sprintf("[Timer %d] Scheduled message failed. See [Timers](#/timers) before creating another schedule.", timerID)
	case "missed":
		return fmt.Sprintf("[Timer %d] Scheduled message missed its time and was not sent. See [Timers](#/timers).", timerID)
	default:
		return fmt.Sprintf("[Timer %d] Delivery is uncertain. Check the destination before any new send; see [Timers](#/timers).", timerID)
	}
}

// deliverOutcomes opens a fresh Back Office chat for every undelivered
// outcome, marks it delivered in the same transaction and wakes the agent
// there. The chat and the delivered mark commit or fail together, so a restart
// retries the handoff, never the send, and never leaves a duplicate chat
// behind. If the trigger cannot open a chat the handoff waits for the next
// sweep.
func (s *Service) deliverOutcomes(ctx context.Context) error {
	if s.opts.Trigger == nil {
		// Without a trigger no outcome chat can be opened; the handoffs wait.
		return nil
	}
	for {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		var id int64
		var runAt, state, title string
		err = tx.QueryRowContext(ctx, `SELECT o.timer_id, o.run_at, o.outcome, COALESCE(t.title, '') FROM timer_outcomes o
			LEFT JOIN timers t ON t.id = o.timer_id
			WHERE o.delivered = 0 ORDER BY o.timer_id, o.run_at LIMIT 1`).Scan(&id, &runAt, &state, &title)
		if errors.Is(err, sql.ErrNoRows) {
			_ = tx.Rollback()
			return nil
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		chat, err := s.opts.Trigger(ctx, tx, outcomeTitle(title), outcomeText(id, state))
		if err != nil {
			// The chat could not be opened; the handoff waits for the next
			// sweep rather than failing it.
			_ = tx.Rollback()
			return nil
		}
		if _, err = tx.ExecContext(ctx, `UPDATE timer_outcomes SET delivered=1 WHERE timer_id=? AND run_at=? AND delivered=0`, id, runAt); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			_ = tx.Rollback()
			return err
		}
		if s.opts.Wake != nil {
			s.opts.Wake(chat)
		}
	}
}
