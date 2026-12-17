// This file adds the version 34 schema step: the embedding layer. It holds the
// vectors (one per embedded chunk, tagged with the model and size that made
// it) and the single row of embedding settings. Vectors are a cache: they can
// always be rebuilt from the chunks, so clearing them loses nothing.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV34 adds the vector and settings tables. Existing data is not
// touched, and the step can be repeated safely.
func migrateV34(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 34 {
		return nil
	}
	for _, stmt := range []string{
		// A vector is deleted with its chunk. model and dims say how it was made;
		// a search only uses vectors that match the current settings.
		`CREATE TABLE IF NOT EXISTS content_vectors (
 chunk_id INTEGER PRIMARY KEY REFERENCES content_chunks(id) ON DELETE CASCADE,
 model TEXT NOT NULL CHECK(length(model) BETWEEN 1 AND 64),
 dims INTEGER NOT NULL CHECK(dims BETWEEN 1 AND 4096),
 vec BLOB NOT NULL CHECK(length(vec) = dims * 4)
)`,
		// One row. generation grows whenever vectors are cleared, so a batch that
		// was in flight during a change is discarded instead of stored.
		// reindexing is 1 from a model change until the queue is empty again.
		`CREATE TABLE IF NOT EXISTS embed_settings (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 enabled INTEGER NOT NULL CHECK(enabled IN (0, 1)),
 model TEXT NOT NULL CHECK(length(model) BETWEEN 1 AND 64),
 dims INTEGER NOT NULL CHECK(dims BETWEEN 1 AND 4096),
 threads INTEGER NOT NULL CHECK(threads BETWEEN 1 AND 64),
 reindex_threads INTEGER NOT NULL CHECK(reindex_threads BETWEEN 1 AND 64),
 generation INTEGER NOT NULL DEFAULT 1,
 reindexing INTEGER NOT NULL DEFAULT 0 CHECK(reindexing IN (0, 1))
)`,
		`INSERT OR IGNORE INTO embed_settings(id, enabled, model, dims, threads, reindex_threads)
 VALUES (1, 1, 'embeddinggemma-2-q8', 768, 4, 4)`,
		"PRAGMA user_version = 34",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 34: %w", err)
		}
	}
	return nil
}
