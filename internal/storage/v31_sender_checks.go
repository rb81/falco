// This file adds the version 31 schema: the sender checks (SPF, DKIM, DMARC)
// a plugin reported for each received message.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV31 adds channel_messages.auth (empty means the checks are unknown).
// Existing rows get "", and the step can be repeated safely.
func migrateV31(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 31 {
		return nil
	}
	if err := addColumn(ctx, tx, "channel_messages", "auth", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("migrate to version 31: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 31"); err != nil {
		return fmt.Errorf("migrate to version 31: %w", err)
	}
	return nil
}
