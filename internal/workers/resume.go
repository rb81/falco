// This file lets a worker carry on after a restart or a limit. A resumed
// worker is queued again and is given a short note of its earlier progress,
// because its conversation with the model is not kept between runs.
package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// maxProgressNote keeps the note well inside one guidance message.
	maxProgressNote = 6000
	// progressCalls is how many recent tool calls the note lists.
	progressCalls = 25
	// progressResults is how many recent tool results the note quotes.
	progressResults = 6
	// progressExcerpt is the most text quoted from one earlier tool result.
	progressExcerpt = 500
	// maxProgressSummary is the most text quoted from the worker's latest
	// context summary, which covers the work the recent lists below do not.
	maxProgressSummary = 3000
)

// cutText shortens text to at most size bytes without splitting a character.
func cutText(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size] + "…"
}

// latestSummary returns the newest context summary of a worker, or "". The
// summary tables are created on demand, so a missing table means no summary.
func latestSummary(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var text string
	err := tx.QueryRowContext(ctx, `SELECT text FROM context_summaries WHERE scope = ? ORDER BY id DESC LIMIT 1`, "worker:"+id).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "no such table")) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read worker summary: %w", err)
	}
	return text, nil
}

// progressNote describes what a worker already did, from its logs and results.
func progressNote(ctx context.Context, tx *sql.Tx, id, why string) (string, error) {
	var b strings.Builder
	b.WriteString(why + " Carry on from your earlier progress instead of starting again. ")
	b.WriteString("You no longer see your earlier messages, so here is what you did.\n")
	summary, err := latestSummary(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if summary != "" {
		b.WriteString("Your own notes on the work before that:\n" + cutText(summary, maxProgressSummary) + "\n")
	}
	rows, err := tx.QueryContext(ctx, `SELECT kind, name, detail FROM (
		SELECT id, kind, name, detail FROM worker_call_logs
		WHERE worker_id = ? AND kind IN ('tool_call', 'tool_error') ORDER BY id DESC LIMIT ?) ORDER BY id`, id, progressCalls)
	if err != nil {
		return "", fmt.Errorf("read worker progress: %w", err)
	}
	b.WriteString("Recent tool calls:\n")
	for rows.Next() {
		var kind, name, detail string
		if err := rows.Scan(&kind, &name, &detail); err != nil {
			rows.Close()
			return "", fmt.Errorf("scan worker progress: %w", err)
		}
		label := "- " + name + " " + cutText(detail, 120)
		if kind == "tool_error" {
			label = "- (failed) " + name + ": " + cutText(detail, 120)
		}
		b.WriteString(label + "\n")
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", fmt.Errorf("iterate worker progress: %w", err)
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `SELECT tool, content FROM (
		SELECT r.rowid AS id, r.tool, c.text AS content FROM results r
		JOIN content_items i ON i.kind = 'result' AND i.ref = r.id
		JOIN content_chunks c ON c.item_id = i.id AND c.number = 1
		WHERE r.task_id = ? ORDER BY r.rowid DESC LIMIT ?) ORDER BY id`, id, progressResults)
	if err != nil {
		return "", fmt.Errorf("read worker results: %w", err)
	}
	defer rows.Close()
	b.WriteString("Start of your most recent tool results:\n")
	for rows.Next() {
		var tool, content string
		if err := rows.Scan(&tool, &content); err != nil {
			return "", fmt.Errorf("scan worker results: %w", err)
		}
		b.WriteString("- " + tool + ": " + cutText(strings.TrimSpace(content), progressExcerpt) + "\n")
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("iterate worker results: %w", err)
	}
	return cutText(b.String(), maxProgressNote), nil
}

// addProgressNote queues the progress note as guidance for a requeued worker.
func addProgressNote(ctx context.Context, tx *sql.Tx, id, why string) error {
	note, err := progressNote(ctx, tx, id, why)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_messages(worker_id, content, created_at) VALUES (?, ?, ?)`,
		id, note, nowText()); err != nil {
		return fmt.Errorf("queue progress note: %w", err)
	}
	return nil
}

// Resume queues a worker that hit a limit or was interrupted so it carries on
// with new limits. Any other state is a conflict, and so is a pending stop
// request: a resume never erases a stop, mirroring Recover. The limits must
// stay inside the same ceilings Create enforces, whatever the caller passes.
func (s *Store) Resume(ctx context.Context, id string, maxToolCalls, maxSeconds int) (Worker, error) {
	if maxToolCalls < 1 || maxToolCalls > MaxToolCalls || maxSeconds < 1 || maxSeconds > MaxRunSeconds {
		return Worker{}, errors.New("invalid worker limits")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Worker{}, fmt.Errorf("begin worker resume: %w", err)
	}
	defer tx.Rollback()
	now := nowText()
	var updated string
	err = tx.QueryRowContext(ctx, `UPDATE workers SET status = ?, error = '', summary = '', result_id = NULL,
		max_tool_calls = ?, max_seconds = ?, updated_at = ?
		WHERE id = ? AND (status = ? OR (status = ? AND error = ?)) AND stop_requested = 0 RETURNING id`,
		Queued, maxToolCalls, maxSeconds, now, id, LimitReached, Failed, Interrupted).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		var exists int
		if tx.QueryRowContext(ctx, `SELECT 1 FROM workers WHERE id = ?`, id).Scan(&exists) != nil {
			return Worker{}, ErrNotFound
		}
		return Worker{}, ErrConflict
	}
	if err != nil {
		return Worker{}, fmt.Errorf("resume worker: %w", err)
	}
	if err := addEvent(ctx, tx, id, Queued, "resumed", now); err != nil {
		return Worker{}, err
	}
	if err := addProgressNote(ctx, tx, id, "You were stopped before you finished and have been given more room."); err != nil {
		return Worker{}, err
	}
	worker, err := scanWorker(tx.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM workers WHERE id = ?", id))
	if err != nil {
		return Worker{}, fmt.Errorf("read resumed worker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Worker{}, fmt.Errorf("commit worker resume: %w", err)
	}
	return worker, nil
}
