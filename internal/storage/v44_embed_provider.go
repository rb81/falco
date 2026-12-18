// This file adds the version 44 schema step: the embedding settings move to the
// new engine and provider design. The local engine now offers three models and
// runs on the CPU only (no accelerator choice). The optional provider is no
// longer a web address with its own API key; it is an inference provider
// (a plugin instance with the inference adapter) plus one of its models. The
// old table is rebuilt because its provider check cannot be altered in place.
// Vectors made by the old model or provider are useless to the new ones, so
// they are deleted and every chunk is queued again. (The old provider's API
// key lives in the secrets store, which is not part of this schema; the app
// removes it at start-up.)
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV44 rebuilds embed_settings and queues a full re-index. It is safe to
// repeat: once the new column exists the step only moves the version on.
func migrateV44(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 44 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('embed_settings') WHERE name = 'provider_instance'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 44: %w", err)
	}
	stmts := []string{"PRAGMA user_version = 44"}
	if has == 0 {
		stmts = append([]string{
			`CREATE TABLE embed_settings_new (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 enabled INTEGER NOT NULL CHECK(enabled IN (0, 1)),
 paused INTEGER NOT NULL DEFAULT 0 CHECK(paused IN (0, 1)),
 model TEXT NOT NULL CHECK(length(model) BETWEEN 1 AND 64),
 dims INTEGER NOT NULL CHECK(dims BETWEEN 1 AND 4096),
 threads INTEGER NOT NULL CHECK(threads BETWEEN 1 AND 64),
 reindex_threads INTEGER NOT NULL CHECK(reindex_threads BETWEEN 1 AND 64),
 generation INTEGER NOT NULL DEFAULT 1,
 reindexing INTEGER NOT NULL DEFAULT 0 CHECK(reindexing IN (0, 1)),
 provider TEXT NOT NULL DEFAULT 'local' CHECK(provider IN ('local', 'inference')),
 provider_instance TEXT NOT NULL DEFAULT '' CHECK(length(provider_instance) <= 128),
 provider_model TEXT NOT NULL DEFAULT '' CHECK(length(provider_model) <= 200),
 provider_dims INTEGER NOT NULL DEFAULT 0 CHECK(provider_dims BETWEEN 0 AND 4096),
 provider_consent TEXT NOT NULL DEFAULT '' CHECK(length(provider_consent) <= 2000),
 provider_consent_at INTEGER NOT NULL DEFAULT 0
)`,
			// The old model and any old provider are replaced; 2 threads is the
			// new quiet default for settings still at the old default of 4.
			`INSERT INTO embed_settings_new(id, enabled, paused, model, dims, threads, reindex_threads, generation, reindexing)
 SELECT id, enabled, paused, 'qwen3-embedding-0.6b-q8', 768, CASE WHEN threads = 4 THEN 2 ELSE threads END,
 reindex_threads, generation + 1, 1 FROM embed_settings`,
			`DROP TABLE embed_settings`,
			`ALTER TABLE embed_settings_new RENAME TO embed_settings`,
			`DELETE FROM content_vectors`,
			`UPDATE content_chunks SET embed_state = 'pending', embed_reason = '' WHERE embed_state != 'pending' OR embed_reason != ''`,
		}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 44: %w", err)
		}
	}
	return nil
}
