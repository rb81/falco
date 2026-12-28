// This migration refreshes the Back Office workspace's notice text on every
// existing database. Version 86 seeded the workspace with text that predates
// the message_user tool (it told the agent to answer NO_REPLY and never
// mentioned the one-message rule); this migration replaces the stored
// instructions of the system-owned workspace with the current notice (see
// docs/workspaces.md). The system workspace's instructions are Falco's own
// text — the store refuses user edits to them — so updating the row where
// system = 1 cannot overwrite a user's words. Fresh databases run version
// 86's seed and then this update, so new and upgraded installations end up
// with the same text. Re-running the migration on a rewound database is safe:
// it writes the same text again.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// backOfficeNoticeV88 is the Back Office notice text current since version 88.
// The chat agent reads it as the workspace instructions of every Back Office
// chat, so it says what the workspace is for and how to answer in plain words.
const backOfficeNoticeV88 = "This workspace is owned by Falco, not by the user: it is the assistant's own working space for things that arrive from outside a chat. Inbound requests, timers and other triggers each open their own fresh chat here, with an event message that says what happened; work from that event. When a run has something to tell the user, send exactly one message with the message_user tool: prepare the complete, conclusive response before sending it, because no second message is possible in the same run. When there is nothing for the user, ending the run quietly without sending anything is correct. Chats in this workspace are working chats, not conversations with the user: when the user writes in one, the chat moves to the global chat list and is kept. This workspace cannot be renamed or deleted; the user can hide it in Settings."

// migrateV88 replaces the stored Back Office notice with the current text on
// every database that still carries the old one. The update touches only the
// system-owned workspace; user workspaces keep their own instructions.
func migrateV88(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 88 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspaces SET instructions = ? WHERE system = 1`, backOfficeNoticeV88); err != nil {
		return fmt.Errorf("migrate to version 88: update Back Office notice: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 88`); err != nil {
		return fmt.Errorf("migrate to version 88: %w", err)
	}
	return nil
}
