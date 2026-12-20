// This migration invalidates file-account health when the checked configuration or authorization changes.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var fileAccountHealthTriggers = []string{
	`CREATE TRIGGER file_health_invalidate_on_instance_change
AFTER UPDATE OF plugin_id, plugin_version, settings_json, enabled, approved_digest,
 approved_http_insecure, approved_private_net ON plugin_instances
WHEN EXISTS (SELECT 1 FROM plugins WHERE adapter = 'files' AND
 ((id = NEW.plugin_id AND version = NEW.plugin_version) OR
  (id = OLD.plugin_id AND version = OLD.plugin_version)))
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_access_insert
AFTER INSERT ON instance_access
WHEN EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = NEW.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_access_update
AFTER UPDATE ON instance_access
WHEN EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = NEW.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_access_delete
AFTER DELETE ON instance_access
WHEN EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = OLD.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = OLD.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_target_insert
AFTER INSERT ON file_target_approvals
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_target_update
AFTER UPDATE ON file_target_approvals
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_target_delete
AFTER DELETE ON file_target_approvals
BEGIN
 DELETE FROM instance_health WHERE instance_id = OLD.instance_id;
END`,
}

// migrateV68 clears unbound historical file checks and installs validated invalidation triggers.
func migrateV68(ctx context.Context, tx *sql.Tx, version int) error {
	for _, trigger := range fileAccountHealthTriggers {
		if err := installValidatedTrigger(ctx, tx, trigger, version >= 68); err != nil {
			return err
		}
	}
	if version < 68 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM instance_health WHERE instance_id IN
			(SELECT i.id FROM plugin_instances i JOIN plugins p
			 ON p.id = i.plugin_id AND p.version = i.plugin_version WHERE p.adapter = 'files')`); err != nil {
			return fmt.Errorf("clear unbound file account health: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 68`); err != nil {
			return fmt.Errorf("set schema version 68: %w", err)
		}
	}
	return nil
}
