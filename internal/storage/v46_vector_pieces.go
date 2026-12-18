// This file adds the version 46 schema step: a chunk may now have several
// vectors, one per piece of its text, so meaning search sees all of a long
// chunk and matches the passage that is relevant. The vectors table gets a
// piece number and its key becomes (chunk, piece). Existing vectors become
// piece 0. A local setup was embedded under the old rules (an average, or only
// the start of long chunks), so it is cleared and indexed again; vectors from
// an inference provider are one per chunk already and are kept.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV46 adds the piece column and queues a local re-index. It is safe to repeat.
func migrateV46(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 46 {
		return nil
	}
	var has int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('content_vectors') WHERE name = 'piece'`).Scan(&has); err != nil {
		return fmt.Errorf("migrate to version 46: %w", err)
	}
	var stmts []string
	if has == 0 {
		stmts = append(stmts,
			`CREATE TABLE content_vectors_new (
 chunk_id INTEGER NOT NULL REFERENCES content_chunks(id) ON DELETE CASCADE,
 piece INTEGER NOT NULL DEFAULT 0 CHECK(piece >= 0),
 model TEXT NOT NULL CHECK(length(model) BETWEEN 1 AND 64),
 dims INTEGER NOT NULL CHECK(dims BETWEEN 1 AND 4096),
 vec BLOB NOT NULL CHECK(length(vec) = dims * 4),
 PRIMARY KEY (chunk_id, piece)
)`,
			`INSERT INTO content_vectors_new(chunk_id, piece, model, dims, vec) SELECT chunk_id, 0, model, dims, vec FROM content_vectors`,
			`DROP TABLE content_vectors`,
			`ALTER TABLE content_vectors_new RENAME TO content_vectors`)
	}
	stmts = append(stmts,
		`UPDATE content_chunks SET embed_state = 'pending', embed_reason = ''
 WHERE EXISTS (SELECT 1 FROM embed_settings WHERE provider = 'local') AND (embed_state != 'pending' OR embed_reason != '')`,
		`DELETE FROM content_vectors WHERE EXISTS (SELECT 1 FROM embed_settings WHERE provider = 'local')`,
		`UPDATE embed_settings SET generation = generation + 1, reindexing = 1 WHERE provider = 'local'`,
		`PRAGMA user_version = 46`)
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 46: %w", err)
		}
	}
	return nil
}
