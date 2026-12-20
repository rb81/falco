// This migration advances the schema after adding the files adapter to plugins.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV60 records the adapter-check rebuild performed before application-schema validation.
func migrateV60(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 60 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 60`); err != nil {
		return fmt.Errorf("set schema version 60: %w", err)
	}
	return nil
}
