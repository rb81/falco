// This migration makes the Back Office delivery rule explicit in two ways. It
// adds conversations.user_delivered, set on a system-workspace working chat
// when the run produced an owner-visible outcome (a message_user chat or a
// channel message that was sent or may have been sent), so the state is durable
// and readable instead of implied. And it refreshes the stored Back Office
// notice with text that states plainly that the user never sees this workspace:
// a reply written in a Back Office chat is stored but never shown, sent or
// announced to anyone; only message_user and channel sends reach the user. The
// reply bell trigger is refreshed as well (see v89) so a visible reply in a
// Back Office chat linked to received mail rings the bell once when nothing
// was ever delivered to the user — a reply that would otherwise stay
// invisible. See docs/workspaces.md.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// backOfficeNoticeV98 is the Back Office notice text current since version 98.
// The chat agent reads it as the workspace instructions of every Back Office
// chat, so it says what the workspace is for, that the user cannot see it,
// and which outputs reach the user, in plain words.
const backOfficeNoticeV98 = "This workspace is owned by Falco, not by the user: it is the assistant's own working space for things that arrive from outside a chat. Inbound requests, timers and other triggers each open their own fresh chat here, with an event message that says what happened; work from that event. The user does not see this workspace or any chat in it: a reply written here is stored but never shown, sent or announced to anyone. The only outputs that reach the user are the message_user tool — exactly one message per run, opening a fresh chat in the global chat list and ringing the notification bell — and messages sent through a channel, such as a reply email, which appear in the Mailbox. When a run has something to tell the user, deliver it through one of those before ending the run, prepared complete and conclusive, because no second message is possible in the same run. When there is truly nothing for the user, ending the run quietly without sending anything is correct. Chats in this workspace are working chats, not conversations with the user: when the user writes in one, the chat moves to the global chat list and is kept. This workspace cannot be renamed or deleted; the user can hide it in Settings."

// migrateV98 adds the user_delivered column, refreshes the Back Office notice on
// every existing database (the system workspace's instructions are Falco's own
// text, so updating where system = 1 cannot overwrite a user's words), and
// installs the refreshed reply trigger. Fresh databases run version 86's seed
// and then this update, so new and upgraded installations read the same text.
// Re-running on a rewound database is safe: the column is added only when
// missing and the same text and trigger are written again.
func migrateV98(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 98 {
		return nil
	}
	if err := addColumn(ctx, tx, "conversations", "user_delivered", "INTEGER NOT NULL DEFAULT 0 CHECK(user_delivered IN (0, 1))"); err != nil {
		return fmt.Errorf("migrate to version 98: add user_delivered: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET instructions = ? WHERE system = 1`, backOfficeNoticeV98); err != nil {
		return fmt.Errorf("migrate to version 98: update Back Office notice: %w", err)
	}
	if err := migrateReplyTrigger(ctx, tx, version, 98); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 98`); err != nil {
		return fmt.Errorf("migrate to version 98: %w", err)
	}
	return nil
}
