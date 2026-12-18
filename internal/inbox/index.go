// This file backfills and maintains searchable chat text in bounded batches.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/content"
)

// ChatContentKind identifies user and assistant turns in the content index.
const ChatContentKind = "chat"

// IndexChatsBatch advances the durable historical cursor or processes one page.
// Source changes and index writes are serialized in the same transaction.
func IndexChatsBatch(ctx context.Context, db *sql.DB) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Acquire the write lock before reading so a concurrent edit cannot race a save.
	if _, err := tx.ExecContext(ctx, `UPDATE chat_index_progress SET cursor=cursor WHERE id=1`); err != nil {
		return false, err
	}
	var cursor, boundary int64
	if err := tx.QueryRowContext(ctx, `SELECT cursor,boundary FROM chat_index_progress WHERE id=1`).Scan(&cursor, &boundary); err != nil {
		return false, err
	}
	if cursor < boundary {
		rows, err := tx.QueryContext(ctx, `SELECT id,
 (kind<>'assistant' OR trim(content)<>'NO_REPLY'),
 (kind IN ('user','assistant','review') AND (coalesce(name,'')='' OR (kind='user' AND name='worker_completion')))
 FROM conversation_turns WHERE id>? AND id<=? ORDER BY id LIMIT 64`, cursor, boundary)
		if err != nil {
			return false, err
		}
		type turn struct {
			id         int64
			visible    bool
			searchable bool
		}
		var turns []turn
		for rows.Next() {
			var t turn
			if err := rows.Scan(&t.id, &t.visible, &t.searchable); err != nil {
				rows.Close()
				return false, err
			}
			turns = append(turns, t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false, err
		}
		for _, t := range turns {
			cursor = t.id
			if t.searchable && t.visible {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chat_index_queue(turn_id)
 SELECT ? WHERE NOT EXISTS (SELECT 1 FROM content_items WHERE kind='chat' AND ref=CAST(? AS TEXT))`, t.id, t.id); err != nil {
					return false, err
				}
			}
		}
		if len(turns) == 0 {
			cursor = boundary
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chat_index_progress SET cursor=? WHERE id=1`, cursor); err != nil {
			return false, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.turn_id,t.conversation_id,coalesce(CAST(substr(CAST(t.content AS BLOB),1,?) AS TEXT),'') FROM chat_index_queue q
 JOIN conversation_turns t ON t.id=q.turn_id WHERE q.state='pending' ORDER BY q.turn_id LIMIT 8`, content.MaxItemBytes+1)
	if err != nil {
		return false, err
	}
	type queued struct {
		id           int64
		thread, text string
	}
	var batch []queued
	for rows.Next() {
		var t queued
		if err := rows.Scan(&t.id, &t.thread, &t.text); err != nil {
			rows.Close()
			return false, err
		}
		batch = append(batch, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	for _, t := range batch {
		state, reason := "", ""
		switch {
		case len(t.text) > content.MaxItemBytes:
			state, reason = "failed", "text exceeds the chat indexing limit"
		case !utf8.ValidString(t.text):
			state, reason = "failed", "text is not valid UTF-8"
		case strings.TrimSpace(t.text) == "":
			state, reason = "skipped", "empty text"
		default:
			_, err = content.SaveTx(ctx, tx, content.Item{Kind: ChatContentKind, Ref: strconv.FormatInt(t.id, 10), Thread: t.thread}, t.text, content.Options{})
			if errors.Is(err, content.ErrInvalid) {
				state, reason = "failed", "invalid chat content"
			} else if err != nil {
				return false, fmt.Errorf("index chat turn: %w", err)
			}
		}
		if state == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM chat_index_queue WHERE turn_id=?`, t.id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE chat_index_queue SET state=?,reason=? WHERE turn_id=?`, state, reason, t.id)
		}
		if err != nil {
			return false, err
		}
	}
	return len(batch) > 0 || cursor < boundary, tx.Commit()
}

// RunChatIndex resumes unfinished chat indexing and reports sustained failures.
func RunChatIndex(ctx context.Context, db *sql.DB, report func(error)) {
	reported := false
	for ctx.Err() == nil {
		busy, err := IndexChatsBatch(ctx, db)
		if err != nil && ctx.Err() == nil && !reported {
			if report != nil {
				report(err)
			}
			reported = true
		} else if err == nil {
			reported = false
		}
		if err == nil && busy {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
