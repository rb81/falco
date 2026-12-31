// This migration fixes the bell's reply trigger on every existing database.
// The trigger used to fire on every run that left the running state, so a
// quiet Back Office run — one that answered with the NO_REPLY sentinel and
// said nothing visible — rang the bell pointing at a chat where nothing was
// said. The corrected trigger fires only when the run needs attention (it did
// not end idle+completed) or when its newest assistant turn is a real reply.
//
// The bell's tables and triggers are created by the web server at start-up,
// not by migrations, so this migration can only replace the trigger on
// databases where the web server has already run (the notifications table
// exists); a database without it gets the trigger from the web server's
// start-up schema, which carries this same definition (see
// internal/web/notify.go). Dropping first and recreating only when the table
// exists keeps both paths consistent and the migration idempotent: re-running
// it on a rewound database writes the same trigger again.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// SQLTrimSpaceChars is SQLite's trim character-list expression for the Unicode
// White_Space characters removed by Go's strings.TrimSpace.
const SQLTrimSpaceChars = `char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288)`

// NotifyAgentRepliedTrigger is the bell's reply trigger: one notification when
// a run leaves the running state and either needs attention (it did not end
// idle with outcome completed) or produced a visible reply — its newest
// assistant turn is neither blank nor the NO_REPLY sentinel after trimming.
// Outside the Back Office that is the whole rule. Inside the system workspace
// the trigger stays quiet except for one case: a visible reply in a chat
// linked to received mail when nothing was ever delivered to the user
// (conversations.user_delivered = 0, schema v98) — a reply that would
// otherwise never be seen, so the bell points at the chat instead. The
// definition lives here so the database migrations and the web server's
// start-up schema install exactly the same trigger; the web server creates the
// notifications table it writes to.
const NotifyAgentRepliedTrigger = `CREATE TRIGGER IF NOT EXISTS notify_agent_replied AFTER UPDATE OF state ON conversation_runs
WHEN old.state = 'running' AND new.state <> 'running'
AND (
	(
		NOT EXISTS (
			SELECT 1 FROM conversations c JOIN workspaces w ON w.id = c.workspace_id
			WHERE c.id = new.conversation_id AND w.system = 1
		)
		AND (
			new.state <> 'idle' OR new.outcome <> 'completed'
			OR COALESCE((SELECT trim(t.content, ` + SQLTrimSpaceChars + `) FROM conversation_turns t
				WHERE t.conversation_id = new.conversation_id AND t.kind = 'assistant'
				ORDER BY t.id DESC LIMIT 1), '') NOT IN ('', 'NO_REPLY')
		)
	)
	OR
	(
		EXISTS (
			SELECT 1 FROM conversations c JOIN workspaces w ON w.id = c.workspace_id
			WHERE c.id = new.conversation_id AND w.system = 1
		)
		AND COALESCE((SELECT trim(t.content, ` + SQLTrimSpaceChars + `) FROM conversation_turns t
			WHERE t.conversation_id = new.conversation_id AND t.kind = 'assistant'
			ORDER BY t.id DESC LIMIT 1), '') NOT IN ('', 'NO_REPLY')
		AND COALESCE((SELECT c.user_delivered FROM conversations c WHERE c.id = new.conversation_id), 0) = 0
		AND EXISTS (
			SELECT 1 FROM channel_messages m
			WHERE m.conversation_id = new.conversation_id
			AND m.direction = 'in' AND m.status = 'received' AND m.deleted_at IS NULL
		)
	)
)
BEGIN
	INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
	VALUES (
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'reply' ELSE 'reply_problem' END,
		CASE WHEN new.state = 'idle' AND new.outcome = 'completed' THEN 'Falco has replied'
			ELSE 'Falco needs a look' END,
		COALESCE(NULLIF((SELECT title FROM conversations WHERE id = new.conversation_id), ''), 'A conversation'),
		'#/chat/' || new.conversation_id,
		new.conversation_id,
		strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;`

// migrateV89 replaces the bell's reply trigger with the corrected definition
// on every database that carries it. The trigger is web-server machinery, so
// it exists only where the notifications table exists; there it is dropped and
// recreated, and anywhere else the drop is a no-op and the web server's
// start-up schema creates the corrected trigger when it runs.
func migrateV89(ctx context.Context, tx *sql.Tx, version int) error {
	return migrateReplyTrigger(ctx, tx, version, 89)
}

// migrateReplyTrigger installs the shared definition wherever the bell has
// already been initialized and advances the stored schema version.
func migrateReplyTrigger(ctx context.Context, tx *sql.Tx, version, target int) error {
	if version >= target {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS notify_agent_replied`); err != nil {
		return fmt.Errorf("migrate to version %d: drop old reply trigger: %w", target, err)
	}
	var hasTable int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'notifications'`).Scan(&hasTable); err != nil {
		return fmt.Errorf("migrate to version %d: check notifications table: %w", target, err)
	}
	if hasTable > 0 {
		if _, err := tx.ExecContext(ctx, NotifyAgentRepliedTrigger); err != nil {
			return fmt.Errorf("migrate to version %d: recreate reply trigger: %w", target, err)
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", target)); err != nil {
		return fmt.Errorf("migrate to version %d: %w", target, err)
	}
	return nil
}
