// This file adds the version 41 schema step: the optional remote embedding
// provider on the embedding settings. Off by default (provider 'local'). The
// consent columns hold the statement the user agreed to and when; the API key
// is never stored here, only in the secrets store.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV41 adds the provider columns. It is safe to repeat.
func migrateV41(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 41 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('embed_settings') WHERE name = 'provider'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 41: %w", err)
	}
	stmts := []string{"PRAGMA user_version = 41"}
	if has == 0 {
		stmts = append([]string{
			`ALTER TABLE embed_settings ADD COLUMN provider TEXT NOT NULL DEFAULT 'local' CHECK(provider IN ('local', 'remote'))`,
			`ALTER TABLE embed_settings ADD COLUMN remote_url TEXT NOT NULL DEFAULT '' CHECK(length(remote_url) <= 2048)`,
			`ALTER TABLE embed_settings ADD COLUMN remote_model TEXT NOT NULL DEFAULT '' CHECK(length(remote_model) <= 200)`,
			`ALTER TABLE embed_settings ADD COLUMN remote_dims INTEGER NOT NULL DEFAULT 0 CHECK(remote_dims BETWEEN 0 AND 4096)`,
			`ALTER TABLE embed_settings ADD COLUMN remote_consent TEXT NOT NULL DEFAULT '' CHECK(length(remote_consent) <= 2000)`,
			`ALTER TABLE embed_settings ADD COLUMN remote_consent_at INTEGER NOT NULL DEFAULT 0`,
		}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 41: %w", err)
		}
	}
	return nil
}
