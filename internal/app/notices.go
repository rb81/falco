// This file wires the system notification service into the application: the
// terminal cascade for timers, the agent's notice decisions, and the janitor
// that enforces every hidden-chat and notice lifecycle in the background.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"falco/internal/notices"
	"falco/internal/orchestrator"
	"falco/internal/timers"
)

// hiddenChat reports whether a conversation is still hidden: it holds an
// event, no user turns, and no agent reply other than the quiet sentinel.
// Only such chats may ever be auto-deleted; a chat the owner has engaged
// with is a user chat and is never touched by a cascade.
func hiddenChat(ctx context.Context, db *sql.DB, id string) bool {
	if id == "" {
		return false
	}
	var hidden int
	err := db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM inbox_messages WHERE conversation_id = ? AND event = 1)
		AND NOT EXISTS (SELECT 1 FROM conversation_turns WHERE conversation_id = ? AND kind = 'user' AND name = '')
		AND NOT EXISTS (SELECT 1 FROM conversation_turns WHERE conversation_id = ? AND kind = 'assistant' AND trim(content) <> 'NO_REPLY')`,
		id, id, id).Scan(&hidden)
	return err == nil && hidden == 1
}

// cascadeChats deletes the given chats, but only while they are still hidden.
// User chats are never auto-deleted.
func (a *App) cascadeChats(ctx context.Context, chatIDs []string) {
	seen := make(map[string]bool, len(chatIDs))
	for _, id := range chatIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if !hiddenChat(ctx, a.DB, id) {
			continue
		}
		if err := a.Loop.Delete(ctx, id); err != nil {
			log.Printf("cascade hidden chat %s: %v", id, err)
		}
	}
}

// timerTerminal is the timers service's terminal hook: when a timer leaves
// pending/review or is deleted, its notices go and its hidden chat follows.
func (a *App) timerTerminal(ctx context.Context, t timers.Timer) {
	chats, err := a.notices.DeleteForOwner(ctx, "timer", strconv.FormatInt(t.ID, 10))
	if err != nil {
		log.Printf("timer %d notice cascade: %v", t.ID, err)
		return
	}
	a.cascadeChats(ctx, chats)
}

// decideNotice records the agent's decision on a notice's owner object and
// runs the owner's lifecycle. Timer notices are decided with timer_run and
// timer_discard instead; this handles the inbound-message notices. Usage
// problems (unknown notice, wrong owner kind) are returned wrapped in
// orchestrator.ErrNoticeUsage before anything mutates, so the loop feeds them
// back to the model instead of treating the run as an uncertain mutation.
func (a *App) decideNotice(ctx context.Context, id int64, decision string) error {
	n, err := a.notices.Get(ctx, id)
	if err != nil {
		if errors.Is(err, notices.ErrNotFound) {
			return fmt.Errorf("%w: no such notice; view unseen notices with the notices tool first", orchestrator.ErrNoticeUsage)
		}
		return err
	}
	if n.OwnerType != "channel_message" {
		return fmt.Errorf("%w: timer notices are decided with timer_run or timer_discard", orchestrator.ErrNoticeUsage)
	}
	msgID, err := strconv.ParseInt(n.OwnerID, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: notice owner id", orchestrator.ErrNoticeUsage)
	}
	switch decision {
	case "action":
		// The agent did something about it; the decision is recorded on the
		// message and the hidden chat has served its purpose.
		if _, err := a.DB.ExecContext(ctx, `UPDATE channel_messages SET notice_decision = 'action' WHERE id = ?`, msgID); err != nil {
			return err
		}
		if err := a.notices.Delete(ctx, id); err != nil {
			return err
		}
		a.cascadeChats(ctx, []string{n.ChatID})
		return nil
	case "ignore":
		// Nothing needed: record it and archive the chat for 24 hours; the
		// janitor deletes it when the archive expires.
		if _, err := a.DB.ExecContext(ctx, `UPDATE channel_messages SET notice_decision = 'ignore' WHERE id = ?`, msgID); err != nil {
			return err
		}
		return a.notices.SetExpiry(ctx, id, time.Now().Add(24*time.Hour))
	}
	return errors.New("decision must be action or ignore")
}

// runJanitor enforces the notice and hidden-chat lifecycles in the
// background. The action sites cascade immediately; this is the backstop that
// catches expired ignores, owners deleted elsewhere, and any missed hook.
func (a *App) runJanitor(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.sweepNotices(ctx)
		}
	}
}

// sweepNotices performs one janitor pass.
func (a *App) sweepNotices(ctx context.Context) {
	// Expired ignores: the 24-hour archive has passed.
	if expired, err := a.notices.Expired(ctx, time.Now()); err == nil {
		for _, n := range expired {
			if err := a.notices.Delete(ctx, n.ID); err == nil {
				a.cascadeChats(ctx, []string{n.ChatID})
			}
		}
	}
	// Notices whose owner row is gone: the message or timer was deleted
	// elsewhere, so the notice and its hidden chat go too.
	a.sweepOrphans(ctx, `SELECT n.id, n.chat_id FROM notices n WHERE
		(n.owner_type = 'channel_message' AND NOT EXISTS (SELECT 1 FROM channel_messages m WHERE m.id = CAST(n.owner_id AS INTEGER)))
		OR (n.owner_type = 'timer' AND NOT EXISTS (SELECT 1 FROM timers t WHERE t.id = CAST(n.owner_id AS INTEGER)))`)
	// Notices whose timer left pending/review: backstop for the terminal hook.
	a.sweepOrphans(ctx, `SELECT n.id, n.chat_id FROM notices n JOIN timers t
		ON n.owner_type = 'timer' AND t.id = CAST(n.owner_id AS INTEGER)
		WHERE n.chat_id <> '' AND t.status NOT IN ('pending', 'review')`)
}

// sweepOrphans deletes the notices a query returns and cascades their chats.
func (a *App) sweepOrphans(ctx context.Context, query string) {
	rows, err := a.DB.QueryContext(ctx, query)
	if err != nil {
		log.Printf("notice sweep: %v", err)
		return
	}
	type row struct {
		id   int64
		chat string
	}
	var doomed []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.chat); err != nil {
			rows.Close()
			log.Printf("notice sweep: %v", err)
			return
		}
		doomed = append(doomed, r)
	}
	rows.Close()
	for _, r := range doomed {
		if err := a.notices.Delete(ctx, r.id); err == nil {
			a.cascadeChats(ctx, []string{r.chat})
		}
	}
}
