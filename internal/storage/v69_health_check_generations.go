// This migration binds health to the latest check and invalidates file health when tool approvals change.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

var healthCheckTables = []auxiliaryTable{
	{"instance_health_checks", `CREATE TABLE instance_health_checks (
 instance_id TEXT PRIMARY KEY NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 token BLOB NOT NULL CHECK(typeof(token) = 'blob' AND length(token) = 16)
)`},
}

var fileToolHealthTriggers = []string{
	`CREATE TRIGGER file_health_invalidate_on_tool_insert
AFTER INSERT ON mcp_tools
WHEN EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = NEW.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
 DELETE FROM instance_health_checks WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_tool_update
AFTER UPDATE OF approved, version, definition_json, definition_digest ON mcp_tools
WHEN (NEW.approved IS NOT OLD.approved OR NEW.version IS NOT OLD.version OR
 NEW.definition_json IS NOT OLD.definition_json OR NEW.definition_digest IS NOT OLD.definition_digest)
 AND EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = NEW.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = NEW.instance_id;
 DELETE FROM instance_health_checks WHERE instance_id = NEW.instance_id;
END`,
	`CREATE TRIGGER file_health_invalidate_on_tool_delete
AFTER DELETE ON mcp_tools
WHEN EXISTS (SELECT 1 FROM plugin_instances i JOIN plugins p
 ON p.id = i.plugin_id AND p.version = i.plugin_version
 WHERE i.id = OLD.instance_id AND p.adapter = 'files')
BEGIN
 DELETE FROM instance_health WHERE instance_id = OLD.instance_id;
 DELETE FROM instance_health_checks WHERE instance_id = OLD.instance_id;
END`,
}

// healthCheckInvalidationTriggers mirrors the existing file-state invalidation rules for pending check tokens.
func healthCheckInvalidationTriggers() []string {
	triggers := make([]string, len(fileAccountHealthTriggers))
	for i, trigger := range fileAccountHealthTriggers {
		trigger = strings.Replace(trigger, "CREATE TRIGGER file_health_", "CREATE TRIGGER file_check_", 1)
		triggers[i] = strings.ReplaceAll(trigger, "DELETE FROM instance_health ", "DELETE FROM instance_health_checks ")
	}
	return triggers
}

// migrateV69 installs latest-check tokens and fails closed on changed configuration or tool policy.
func migrateV69(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, healthCheckTables, version >= 69); err != nil {
		return fmt.Errorf("install health check generations: %w", err)
	}
	for _, trigger := range append(healthCheckInvalidationTriggers(), fileToolHealthTriggers...) {
		if err := installValidatedTrigger(ctx, tx, trigger, version >= 69); err != nil {
			return err
		}
	}
	if version < 69 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM instance_health WHERE instance_id IN
			(SELECT i.id FROM plugin_instances i JOIN plugins p
			 ON p.id = i.plugin_id AND p.version = i.plugin_version WHERE p.adapter = 'files')`); err != nil {
			return fmt.Errorf("clear file checks without generations: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 69`); err != nil {
			return fmt.Errorf("set schema version 69: %w", err)
		}
	}
	return nil
}
