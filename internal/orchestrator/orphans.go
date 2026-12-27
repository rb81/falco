// This file finds and removes data left behind by chats that were deleted
// before deletion removed everything a chat owns (workers, summaries, thoughts,
// seen markers and links from records that survive a chat). Such rows point at
// a chat that no longer exists; records that survive a chat, like timers, are
// unlinked rather than removed. Deletion job rows are left out: they are the
// jobs' own record of what to remove and are pruned after a day.
package orchestrator

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// orphanSources are the tables whose rows name a chat by id. A chat id that
// appears in one of them but not in conversations is an orphan. deletion_items
// is deliberately excluded: its rows record deletion jobs, not chat data.
var orphanSources = []string{
	"worker_origins", "conversation_seen", "notifications", "conversation_autopilot",
	"conversation_turns", "conversation_runs", "inbox_messages", "attachments", "cards", "model_usage",
	"agent_thoughts", "timers", "channel_messages", "contact_changes",
}

// WorkerPrefix marks a leftover id that names a background task instead of a
// chat. Tasks with no link to any chat are what older deletes left behind.
const WorkerPrefix = "worker:"

// workerTables lists, for one worker id (?1), the statements that remove
// everything the worker owns. They mirror the worker part of deleteRows.
var workerTables = []string{
	`DELETE FROM context_summary_sources WHERE summary_id IN (SELECT id FROM context_summaries WHERE scope = 'worker:' || ?1)`,
	`DELETE FROM context_summaries WHERE scope = 'worker:' || ?1`,
	`DELETE FROM worker_handoffs WHERE worker_id = ?1`,
	`DELETE FROM artifacts WHERE worker_id = ?1`,
	`DELETE FROM results WHERE task_id = ?1`,
	`DELETE FROM cards WHERE worker_id = ?1`,
	`DELETE FROM worker_attachments WHERE worker_id = ?1`,
	`DELETE FROM worker_events WHERE worker_id = ?1`,
	`DELETE FROM worker_call_logs WHERE worker_id = ?1`,
	`DELETE FROM model_usage WHERE worker_id = ?1`,
	`DELETE FROM inbox_messages WHERE worker_id = ?1`,
	`DELETE FROM workers WHERE id = ?1`,
}

// Orphans returns the leftover ids of deleted chats that still have data
// stored, plus finished background tasks that belong to no chat (marked with
// WorkerPrefix). Older versions removed a chat's link to its tasks but kept
// the tasks; a task made without a chat looks the same, so the user decides.
// Conversation summaries name their chat in scope ("conversation:<id>") rather
// than in a conversation_id column, so they are checked separately.
func (l *Loop) Orphans(ctx context.Context) ([]string, error) {
	found := map[string]bool{}
	for _, table := range orphanSources {
		rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT conversation_id FROM `+table+
			` WHERE COALESCE(conversation_id, '') != '' AND conversation_id NOT IN (SELECT id FROM conversations)`)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				continue
			}
			return nil, fmt.Errorf("find leftover data: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("find leftover data: %w", err)
			}
			found[id] = true
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("find leftover data: %w", err)
		}
	}
	rows, err := l.db.QueryContext(ctx, `SELECT DISTINCT substr(scope, 14) FROM context_summaries
		WHERE scope LIKE 'conversation:%' AND length(scope) > 13
		AND substr(scope, 14) NOT IN (SELECT id FROM conversations)`)
	if err != nil {
		if !strings.Contains(err.Error(), "no such table") {
			return nil, fmt.Errorf("find leftover data: %w", err)
		}
	} else {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("find leftover data: %w", err)
			}
			found[id] = true
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("find leftover data: %w", err)
		}
	}
	rows, err = l.db.QueryContext(ctx, `SELECT id FROM workers WHERE status NOT IN ('queued', 'running')
		AND id NOT IN (SELECT worker_id FROM worker_origins)`)
	if err != nil {
		return nil, fmt.Errorf("find leftover tasks: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("find leftover tasks: %w", err)
		}
		found[WorkerPrefix+id] = true
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("find leftover tasks: %w", err)
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// PurgeOrphan removes what is left of a chat that no longer exists. It uses
// the same cleanup as a normal delete, so it is safe to run again. It checks
// that the chat is really gone before stopping anything, so calling it for a
// live chat never stops that chat's workers or touches its data.
func (l *Loop) PurgeOrphan(ctx context.Context, id string) error {
	if worker, ok := strings.CutPrefix(id, WorkerPrefix); ok {
		return l.purgeWorker(ctx, worker)
	}
	var exists bool
	if err := l.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("purge leftover data: %w", err)
	}
	if exists {
		return nil
	}
	if err := l.stopWorkers(ctx, []string{id}); err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("purge leftover data: %w", err)
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("purge leftover data: %w", err)
	}
	if exists {
		return nil
	}
	if err := deleteRows(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// purgeWorker removes one finished background task that has no chat. A task
// that is linked to a chat or still active is left alone.
func (l *Loop) purgeWorker(ctx context.Context, id string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("purge leftover task: %w", err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workers WHERE id = ?1 AND status NOT IN ('queued', 'running')
		AND id NOT IN (SELECT worker_id FROM worker_origins)`, id).Scan(&n); err != nil {
		return fmt.Errorf("purge leftover task: %w", err)
	}
	if n == 0 {
		return nil
	}
	for _, q := range append([]string{`PRAGMA defer_foreign_keys = ON`}, workerTables...) {
		if _, err := tx.ExecContext(ctx, q, sqlArgs(q, id)...); err != nil && !strings.Contains(err.Error(), "no such table") {
			return fmt.Errorf("purge leftover task: %w", err)
		}
	}
	return tx.Commit()
}
