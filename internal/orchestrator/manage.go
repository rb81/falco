// This file holds the conversation management operations the web chat needs:
// rename, delete (one or many), and rewind (drop a message and everything after it so the
// user can edit or retry). Delete and rewind take the conversation's run slot
// first, so they can never overlap a live run.
package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrStopped is the cancellation cause used when the user stops a run.
var ErrStopped = errors.New("run stopped by the user")

// ErrNotRewindable means the chosen message is not a user message of this conversation.
var ErrNotRewindable = errors.New("only a user message can be edited or retried")

// MaxTitleBytes bounds a conversation title.
const MaxTitleBytes = 120

// withSlot runs fn while this caller holds the conversation's run slot. It
// returns ErrBusy when a run (or an unreviewed operation) already owns it.
func (l *Loop) withSlot(ctx context.Context, id string, fn func(tx *sql.Tx) error) error {
	owner, err := l.claim(ctx, id)
	if err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err == nil {
		err = fn(tx)
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
	}
	release := context.WithoutCancel(ctx)
	if rerr := l.release(release, id, owner, "", false); rerr != nil && err == nil {
		// The slot row may already be gone after a delete; that is fine.
		var exists bool
		if qerr := l.db.QueryRowContext(release, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, id).Scan(&exists); qerr == nil && exists {
			err = rerr
		}
	}
	return err
}

// SetTitle renames a conversation. An empty title restores the automatic one.
func (l *Loop) SetTitle(ctx context.Context, id, title string) error {
	title = strings.TrimSpace(title)
	if !utf8.ValidString(title) || len(title) > MaxTitleBytes || strings.ContainsRune(title, 0) {
		return errors.New("invalid conversation title")
	}
	res, err := l.db.ExecContext(ctx, `UPDATE conversations SET title = ? WHERE id = ?`, title, id)
	if err != nil {
		return fmt.Errorf("rename conversation: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConversationNotFound
	}
	return nil
}

// workersOf selects the ids of the workers a chat started.
const workersOf = `SELECT worker_id FROM worker_origins WHERE conversation_id = ?1`

// deleteRows removes everything a chat owns inside tx: its messages and
// state, its workers with their logs, results, files and summaries, and
// anything searchable made from them. Records that plugins created (sent or
// received messages, contact changes, plugin timers) are only unlinked from
// the chat. It returns ErrBusy while one of the chat's workers is still queued
// or running. It can be repeated safely, so a deletion that was cut short can
// simply run again.
func deleteRows(ctx context.Context, tx *sql.Tx, id string) error {
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workers WHERE status IN ('queued', 'running')
		AND id IN (`+workersOf+`)`, id).Scan(&active); err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	if active > 0 {
		return ErrBusy
	}
	// Rows are removed by worker subquery, so the origins go last. The links
	// between tables are checked when the transaction ends.
	for _, q := range []string{
		`PRAGMA defer_foreign_keys = ON`,
		`DELETE FROM context_summary_sources WHERE summary_id IN (SELECT id FROM context_summaries
			WHERE scope = 'conversation:' || ?1 OR scope IN (SELECT 'worker:' || worker_id FROM worker_origins WHERE conversation_id = ?1))`,
		`DELETE FROM context_summaries WHERE scope = 'conversation:' || ?1
			OR scope IN (SELECT 'worker:' || worker_id FROM worker_origins WHERE conversation_id = ?1)`,
		`DELETE FROM worker_handoffs WHERE worker_id IN (` + workersOf + `)`,
		`DELETE FROM artifacts WHERE worker_id IN (` + workersOf + `)`,
		`DELETE FROM results WHERE task_id IN (` + workersOf + `)`,
		`DELETE FROM results WHERE task_id IN (SELECT 'upload:' || id FROM attachments WHERE conversation_id = ?1)`,
		`DELETE FROM attachments WHERE conversation_id = ?1`,
		`DELETE FROM cards WHERE conversation_id = ?1 OR worker_id IN (` + workersOf + `)`,
		`DELETE FROM worker_attachments WHERE worker_id IN (` + workersOf + `)`,
		`DELETE FROM worker_events WHERE worker_id IN (` + workersOf + `)`,
		`DELETE FROM worker_call_logs WHERE worker_id IN (` + workersOf + `)`,
		`DELETE FROM model_usage WHERE conversation_id = ?1 OR worker_id IN (` + workersOf + `)`,
		`DELETE FROM inbox_messages WHERE worker_id IN (` + workersOf + `)`,
		`UPDATE conversation_runs SET pending_call = NULL WHERE conversation_id = ?1`,
		`DELETE FROM agent_thoughts WHERE conversation_id = ?1`,
		`DELETE FROM conversation_turns WHERE conversation_id = ?1`,
		`DELETE FROM inbox_messages WHERE conversation_id = ?1`,
		`DELETE FROM conversation_runs WHERE conversation_id = ?1`,
		`DELETE FROM conversation_seen WHERE conversation_id = ?1`,
		`DELETE FROM conversation_autopilot WHERE conversation_id = ?1`,
		`DELETE FROM notifications WHERE conversation_id = ?1`,
		// Reminders belong to the chat; timers a plugin set up stay and lose the link.
		`DELETE FROM timers WHERE conversation_id = ?1 AND COALESCE(instance_id, '') = ''`,
		`UPDATE timers SET conversation_id = '' WHERE conversation_id = ?1`,
		`UPDATE channel_messages SET conversation_id = '' WHERE conversation_id = ?1`,
		`UPDATE contact_changes SET conversation_id = '' WHERE conversation_id = ?1`,
		`DELETE FROM workers WHERE id IN (` + workersOf + `)`,
		`DELETE FROM worker_origins WHERE conversation_id = ?1`,
		`DELETE FROM conversations WHERE id = ?1`,
	} {
		// Some stores create their tables on first use; a missing table holds nothing to remove.
		if _, err := tx.ExecContext(ctx, q, sqlArgs(q, id)...); err != nil && !strings.Contains(err.Error(), "no such table") {
			return fmt.Errorf("delete conversation: %w", err)
		}
	}
	return nil
}

// sqlArgs gives a statement its chat id, or nothing for statements without one.
func sqlArgs(q, id string) []any {
	if strings.Contains(q, "?") {
		return []any{id}
	}
	return nil
}

// stopWorkers asks every queued or running worker of the given chats to stop
// and waits a few seconds for them to finish, so their rows can be removed.
// Workers that are still active afterwards make the delete answer ErrBusy.
func (l *Loop) stopWorkers(ctx context.Context, ids []string) error {
	for attempt := 0; attempt < 40; attempt++ {
		active := []string{}
		for _, id := range ids {
			rows, err := l.db.QueryContext(ctx, `SELECT id FROM workers WHERE status IN ('queued', 'running')
				AND id IN (`+workersOf+`)`, id)
			if err != nil {
				return fmt.Errorf("find workers: %w", err)
			}
			for rows.Next() {
				var w string
				if err := rows.Scan(&w); err != nil {
					rows.Close()
					return fmt.Errorf("find workers: %w", err)
				}
				active = append(active, w)
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("find workers: %w", err)
			}
		}
		if len(active) == 0 || l.gateway == nil {
			return nil
		}
		for _, w := range active {
			_ = l.gateway.Stop(ctx, w) // already stopping is fine
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return nil
}

// Delete removes a conversation and everything stored for it.
func (l *Loop) Delete(ctx context.Context, id string) error {
	if err := l.stopWorkers(ctx, []string{id}); err != nil {
		return err
	}
	return l.withSlot(ctx, id, func(tx *sql.Tx) error { return deleteRows(ctx, tx, id) })
}

// DeleteMany removes several conversations all or nothing. It takes every
// conversation's run slot first; if any is missing or busy it releases the ones
// it took and changes nothing (ErrConversationNotFound or ErrBusy). The ids must
// be distinct.
func (l *Loop) DeleteMany(ctx context.Context, ids []string) error {
	if err := l.stopWorkers(ctx, ids); err != nil {
		return err
	}
	owners := make(map[string]string, len(ids))
	releaseAll := func() {
		bg := context.WithoutCancel(ctx)
		for id, owner := range owners {
			_ = l.release(bg, id, owner, "", false)
		}
	}
	for _, id := range ids {
		owner, err := l.claim(ctx, id)
		if err != nil {
			releaseAll()
			return err
		}
		owners[id] = owner
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		releaseAll()
		return fmt.Errorf("delete conversations: %w", err)
	}
	for _, id := range ids {
		if err = deleteRows(ctx, tx, id); err != nil {
			break
		}
	}
	if err == nil {
		err = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
	if err != nil {
		releaseAll()
		return err
	}
	// The slot rows went with the conversations; nothing is left to release.
	return nil
}

// Rewind removes the user message with the given turn ID and every later
// message, so the conversation can continue from just before it. It returns
// the removed message's text so a retry can send it again.
func (l *Loop) Rewind(ctx context.Context, id string, turn int64) (string, error) {
	var text string
	err := l.withSlot(ctx, id, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT content FROM conversation_turns
			WHERE id = ? AND conversation_id = ? AND kind = 'user' AND name = ''`, turn, id).Scan(&text)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotRewindable
		}
		if err != nil {
			return fmt.Errorf("read message: %w", err)
		}
		for _, q := range []string{
			// Hand-offs point at inbox rows that are about to disappear.
			`DELETE FROM worker_handoffs WHERE inbox_id IN (SELECT inbox_id FROM conversation_turns
				WHERE conversation_id = ?1 AND id >= ?2 AND inbox_id IS NOT NULL)`,
			`DELETE FROM agent_thoughts WHERE conversation_id = ?1 AND turn_id >= ?2`,
			`DELETE FROM conversation_turns WHERE conversation_id = ?1 AND id >= ?2`,
			// Typed messages still waiting would otherwise be answered out of
			// order. Waiting worker results are kept so they are not lost.
			`DELETE FROM inbox_messages WHERE conversation_id = ?1
				AND id NOT IN (SELECT inbox_id FROM conversation_turns WHERE inbox_id IS NOT NULL)
				AND id NOT IN (SELECT inbox_id FROM worker_handoffs WHERE inbox_id IS NOT NULL)`,
		} {
			if _, err := tx.ExecContext(ctx, q, id, turn); err != nil {
				return fmt.Errorf("rewind conversation: %w", err)
			}
		}
		return nil
	})
	return text, err
}
