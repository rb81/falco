// This file holds the Back Office pathway. Every trigger that reaches it — an
// inbound message accepted by a channel, a timer fire — is answered with a
// fresh chat in the system-owned Back Office workspace, holding an event
// message that says what happened, and a wake for the agent. A fresh chat per
// trigger bounds the context at what the task needs, because context builds up
// per reply. New trigger sources wire in through the same pathway. The file
// also holds the sweeper that prunes old Back Office chats nobody connected to
// anything. See docs/workspaces.md.
package app

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
)

const (
	// backOfficePruneAfter is how long an unpublished Back Office chat is
	// kept before the sweeper may delete it.
	backOfficePruneAfter = 30 * 24 * time.Hour
	// backOfficePruneInterval is how often the sweeper runs.
	backOfficePruneInterval = 30 * 24 * time.Hour
)

// trigger opens a fresh chat in the Back Office workspace for one trigger,
// holding the event text, links the arrived channel message to the chat when
// messageID names one, and wakes the agent. Chat, event and link commit in one
// transaction, so a trigger never leaves a half-made chat behind. It returns
// the new chat id.
func (a *App) trigger(ctx context.Context, title, text string, messageID int64) (string, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	id, err := a.triggerTx(ctx, tx, title, text, messageID)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if a.Waker != nil {
		a.Waker.Wake(id)
	}
	return id, nil
}

// triggerTx creates the Back Office chat for one trigger inside tx — the chat,
// its event message and the optional channel-message link — and returns the
// new chat id. The caller commits tx and wakes the chat, so the chat and what
// caused it commit or fail together. The workspace is read inside tx because
// the database has one connection.
func (a *App) triggerTx(ctx context.Context, tx *sql.Tx, title, text string, messageID int64) (string, error) {
	bo, err := a.workspaces.SystemTx(ctx, tx)
	if err != nil {
		return "", err
	}
	id, err := inbox.CreateConversationTx(ctx, tx)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET title = ?, workspace_id = ? WHERE id = ?`, title, bo.ID, id); err != nil {
		return "", err
	}
	if _, err := inbox.SendEventTx(ctx, tx, id, text); err != nil {
		return "", err
	}
	if messageID > 0 {
		// The message log keeps the reference to its chat: the prune sweeper
		// reads it to see the chat is connected to a surviving object. Only
		// an inbound message that is not linked yet takes the reference; an
		// outbound message keeps the chat its agent wrote it from.
		res, err := tx.ExecContext(ctx, `UPDATE channel_messages SET conversation_id = ?
			WHERE id = ? AND direction = 'in' AND status = 'received' AND deleted_at IS NULL AND conversation_id = ''`, id, messageID)
		if err != nil {
			return "", err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return "", err
		}
		if n != 1 {
			return "", errors.New("inbound message is no longer available for a Back Office chat")
		}
	}
	return id, nil
}

// notifyInbound is the channel adapter's Notify hook: each accepted inbound
// message gets a fresh Back Office chat, linked to the message through
// channel_messages.conversation_id.
func (a *App) notifyInbound(ctx context.Context, title, text string, messageID int64) error {
	_, err := a.trigger(ctx, title, text, messageID)
	return err
}

// messageUserChat is the handler of the orchestrator's message_user tool: it
// opens a fresh chat in the global chat list (no workspace) holding the
// agent's one message to the user, and records the Back Office working chat
// the agent runs in as the new chat's origin — as data (conversations.
// origin_chat_id), not as text the model must remember. The message is stored
// as an assistant turn, so the chat is listed in the global list at once and
// the agent sees its own message in the history when the user replies there.
// The delivery is not silent: a reply notification rings the bell with a link
// to the new chat, written in the same transaction (the bell's other
// notifications come from database triggers, but this chat is opened by the
// app, not by a run ending, so no trigger covers it). Chat, message and
// notification commit in one transaction. No wake: the message is complete,
// and the user answers when they want. The notifications table is created
// with the web server during app construction, before any run can start, so
// the insert is safe.
func (a *App) messageUserChat(ctx context.Context, originID, text string) (string, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var eligible bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM conversations c
		JOIN workspaces w ON w.id = c.workspace_id WHERE c.id = ? AND w.system = 1)`, originID).Scan(&eligible); err != nil {
		return "", err
	}
	if !eligible {
		return "", orchestrator.ErrMessageUserUnavailable
	}
	// The delivery is owner-visible, so the working chat is marked delivered:
	// a later run in it can check the flag (and the bell trigger stays quiet
	// for its visible replies) once the user has been reached.
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET user_delivered = 1 WHERE id = ?`, originID); err != nil {
		return "", err
	}
	id, err := inbox.CreateConversationTx(ctx, tx)
	if err != nil {
		return "", err
	}
	title := messageTitle(text)
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET title = ?, origin_chat_id = ?, automated_source = 'back_office' WHERE id = ?`,
		title, originID, id); err != nil {
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
		VALUES (?, 'assistant', '', ?, ?)`, id, text, now); err != nil {
		return "", err
	}
	// The bell row mirrors what the reply trigger writes for a run that
	// ended with a visible answer: kind 'reply', the chat's title as the
	// body (or the standing fallback when it is empty), a link to the chat.
	body := title
	if body == "" {
		body = "A conversation"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
		VALUES ('reply', 'Falco has replied', ?, '#/chat/' || ?, ?, ?)`,
		body, id, id, now); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// messageTitle builds the title of a chat opened by a message to the user:
// the first line of the message, bounded like any conversation title.
func messageTitle(text string) string {
	title := strings.TrimSpace(text)
	if i := strings.IndexByte(title, '\n'); i >= 0 {
		title = title[:i]
	}
	for len(title) > orchestrator.MaxTitleBytes {
		_, n := utf8.DecodeLastRuneInString(title)
		title = title[:len(title)-n]
	}
	return title
}

// runBackOfficePrune is the background sweeper: it prunes old unpublished Back
// Office chats once at start-up and then every backOfficePruneInterval, until
// the app stops.
func (a *App) runBackOfficePrune(ctx context.Context) {
	prune := func() {
		if _, err := a.pruneBackOffice(ctx, time.Now().UTC().Add(-backOfficePruneAfter)); err != nil {
			log.Printf("back office prune: %v", err)
		}
	}
	prune()
	ticker := time.NewTicker(backOfficePruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prune()
		}
	}
}

// backOfficePrunableWhere is the predicate for a prunable Back Office chat:
// still in the system workspace, older than the cutoff, unpublished — no user
// message and no visible assistant reply — and connected to no surviving
// object: no linked timer, channel message or worker, no run in progress or
// awaiting review, and no user chat that names it as its origin (a chat the
// agent opened with its one message to the user keeps its working chat alive
// while it exists). A chat with a real (non-NO_REPLY) assistant turn is kept:
// the chat list shows it, so the sweeper preserves it too — the same rule both
// places, and preserving is the safe default. The NO_REPLY sentinel is the
// web layer's quiet-answer marker (internal/web). The sweeper applies this
// predicate twice — to collect candidates and again before each delete — so a
// chat that gained a connection or was promoted in between is kept.
const backOfficePrunableWhere = orchestrator.UnpublishedBackOfficeSQL + ` AND c.created_at < ?
	AND NOT EXISTS (SELECT 1 FROM inbox_messages i WHERE i.conversation_id = c.id AND i.delivered = 0)
	AND NOT EXISTS (SELECT 1 FROM conversation_runs r WHERE r.conversation_id = c.id AND r.state IN ('running', 'uncertain'))
	AND NOT EXISTS (SELECT 1 FROM timers t WHERE t.conversation_id = c.id)
	AND NOT EXISTS (SELECT 1 FROM channel_messages m WHERE m.conversation_id = c.id)
	AND NOT EXISTS (SELECT 1 FROM worker_origins o WHERE o.conversation_id = c.id)
	AND NOT EXISTS (SELECT 1 FROM conversations o WHERE o.origin_chat_id = c.id)`

// pruneBackOffice deletes Back Office chats created before the cutoff that are
// unpublished (no user message and no visible assistant reply) and connected
// to no surviving object. Connected chats, chats with a visible reply and
// chats the user replied to (which promotion moved out of the Back Office)
// are never pruned. It returns how many chats were deleted.
func (a *App) pruneBackOffice(ctx context.Context, cutoff time.Time) (int, error) {
	cutoffText := cutoff.Format(time.RFC3339Nano)
	// The ids are collected and the rows closed before any delete: the
	// database has one connection, so no write may run while rows are open.
	rows, err := a.db.QueryContext(ctx, `SELECT c.id FROM conversations c WHERE `+backOfficePrunableWhere, cutoffText)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	deleted := 0
	for _, id := range ids {
		ok, err := a.pruneBackOfficeChat(ctx, id, cutoffText)
		if err != nil {
			if !errors.Is(err, orchestrator.ErrBusy) && !errors.Is(err, orchestrator.ErrConversationNotFound) {
				log.Printf("back office prune: chat %s: %v", id, err)
			}
			continue
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
}

// pruneBackOfficeChat checks current eligibility under the same lock as deletion.
func (a *App) pruneBackOfficeChat(ctx context.Context, id, cutoff string) (bool, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var eligible bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations c WHERE c.id = ? AND `+backOfficePrunableWhere+`)`,
		id, cutoff).Scan(&eligible); err != nil || !eligible {
		return false, err
	}
	if err := orchestrator.DeleteIdleTx(ctx, tx, id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
