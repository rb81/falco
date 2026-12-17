// This file adds the version 35 schema step: the default number of embedding
// threads goes from 2 to 4, because indexing on two threads was too slow.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV35 moves the old default (2 threads) to the new one (4). Any other
// value is left alone. A user who had set exactly 2 on purpose can set it again.
func migrateV35(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 35 {
		return nil
	}
	for _, stmt := range []string{
		`UPDATE embed_settings SET threads = 4 WHERE threads = 2`,
		"PRAGMA user_version = 35",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 35: %w", err)
		}
	}
	return nil
}
