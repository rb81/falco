// This migration keeps Back Office chat and worker activity out of the bell.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// NotifyWorkerDoneTrigger announces worker outcomes unless the parent chat
// is in the system workspace. Workers without a parent are still announced.
const NotifyWorkerDoneTrigger = `CREATE TRIGGER IF NOT EXISTS notify_worker_done AFTER UPDATE OF status ON workers
WHEN new.status IN ('completed', 'failed', 'limit_reached') AND old.status <> new.status
AND NOT EXISTS (
	SELECT 1 FROM worker_origins o JOIN conversations c ON c.id = o.conversation_id
	JOIN workspaces w ON w.id = c.workspace_id WHERE o.worker_id = new.id AND w.system = 1
)
BEGIN
	INSERT INTO notifications(kind, title, body, link, conversation_id, created_at)
	VALUES (
		CASE new.status WHEN 'completed' THEN 'task_done' WHEN 'limit_reached' THEN 'task_limit' ELSE 'task_failed' END,
		CASE new.status WHEN 'completed' THEN 'A worker is back with results'
			WHEN 'limit_reached' THEN 'A worker ran out of room' ELSE 'A worker hit a snag' END,
		substr(new.goal, 1, 120),
		'#/tasks/' || new.id,
		COALESCE((SELECT conversation_id FROM worker_origins WHERE worker_id = new.id), ''),
		strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;`

// migrateV94 replaces both bell triggers and clears old bell entries whose
// conversation is still in Back Office.
func migrateV94(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 94 {
		return nil
	}
	if err := migrateReplyTrigger(ctx, tx, version, 94); err != nil {
		return err
	}
	var hasTable bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'notifications')`).Scan(&hasTable); err != nil {
		return fmt.Errorf("migrate to version 94: check notifications table: %w", err)
	}
	if !hasTable {
		return nil
	}
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS notify_worker_done`,
		NotifyWorkerDoneTrigger,
		`DELETE FROM notifications WHERE conversation_id IN (
			SELECT c.id FROM conversations c JOIN workspaces w ON w.id = c.workspace_id WHERE w.system = 1
		)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 94: update Back Office notifications: %w", err)
		}
	}
	return nil
}
