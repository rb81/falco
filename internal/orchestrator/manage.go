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

// deleteRows removes every row stored for one conversation inside tx.
func deleteRows(ctx context.Context, tx *sql.Tx, id string) error {
	for _, q := range []string{
		`DELETE FROM worker_handoffs WHERE worker_id IN (SELECT worker_id FROM worker_origins WHERE conversation_id = ?)`,
		`DELETE FROM artifacts WHERE worker_id IN (SELECT worker_id FROM worker_origins WHERE conversation_id = ?)`,
		`DELETE FROM results WHERE task_id IN (SELECT 'upload:' || id FROM attachments WHERE conversation_id = ?)`,
		`DELETE FROM attachments WHERE conversation_id = ?`,
		`DELETE FROM cards WHERE conversation_id = ?`,
		`DELETE FROM worker_origins WHERE conversation_id = ?`,
		`UPDATE conversation_runs SET pending_call = NULL WHERE conversation_id = ?`,
		`DELETE FROM agent_thoughts WHERE conversation_id = ?`,
		`DELETE FROM conversation_turns WHERE conversation_id = ?`,
		`DELETE FROM inbox_messages WHERE conversation_id = ?`,
		`DELETE FROM conversation_runs WHERE conversation_id = ?`,
		`DELETE FROM conversations WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return fmt.Errorf("delete conversation: %w", err)
		}
	}
	return nil
}

// Delete removes a conversation and everything stored for it.
func (l *Loop) Delete(ctx context.Context, id string) error {
	return l.withSlot(ctx, id, func(tx *sql.Tx) error { return deleteRows(ctx, tx, id) })
}

// DeleteMany removes several conversations all or nothing. It takes every
// conversation's run slot first; if any is missing or busy it releases the ones
// it took and changes nothing (ErrConversationNotFound or ErrBusy). The ids must
// be distinct.
func (l *Loop) DeleteMany(ctx context.Context, ids []string) error {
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
