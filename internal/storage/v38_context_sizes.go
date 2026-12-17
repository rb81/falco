// This file adds the version 38 schema step: the context window a user chose
// for a model, kept apart from the provider options (which are sent to the
// provider) and removed together with the provider instance.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV38 creates the model_context_windows table. It is safe to repeat.
func migrateV38(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 38 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS model_context_windows (
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 model TEXT NOT NULL CHECK(length(model) BETWEEN 1 AND 256),
 tokens INTEGER NOT NULL CHECK(tokens BETWEEN 1 AND 10000000),
 PRIMARY KEY (instance_id, model)
)`,
		"PRAGMA user_version = 38",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 38: %w", err)
		}
	}
	return nil
}
