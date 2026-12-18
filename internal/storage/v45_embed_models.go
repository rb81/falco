// This file adds the version 45 schema step: the built-in embedding models
// change to three small Granite models (see internal/embed/model.go). A local
// setup that still names a model which is no longer offered is moved to the new
// default and re-indexed, because vectors from different models cannot be
// compared. Setups that use an inference provider keep their vectors: the
// provider's own model is what they use, so only the unused local name moves.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// The default model and its size; these must match internal/embed/model.go.
const (
	embedDefaultModel = "granite-embedding-97m-multilingual-r2-q8"
	embedDefaultDims  = 384
)

// migrateV45 replaces retired local models. It is safe to repeat.
func migrateV45(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 45 {
		return nil
	}
	stmts := []string{
		// Local use: a retired model means a new default and a full re-index.
		`UPDATE content_chunks SET embed_state = 'pending', embed_reason = ''
 WHERE EXISTS (SELECT 1 FROM embed_settings WHERE provider = 'local' AND model NOT IN
  ('granite-embedding-97m-multilingual-r2-q8', 'granite-embedding-small-english-r2-q8', 'granite-embedding-english-r2-q8'))
 AND (embed_state != 'pending' OR embed_reason != '')`,
		`DELETE FROM content_vectors WHERE EXISTS (SELECT 1 FROM embed_settings WHERE provider = 'local' AND model NOT IN
  ('granite-embedding-97m-multilingual-r2-q8', 'granite-embedding-small-english-r2-q8', 'granite-embedding-english-r2-q8'))`,
		fmt.Sprintf(`UPDATE embed_settings SET model = '%s', dims = %d, generation = generation + 1, reindexing = 1
 WHERE provider = 'local' AND model NOT IN
  ('granite-embedding-97m-multilingual-r2-q8', 'granite-embedding-small-english-r2-q8', 'granite-embedding-english-r2-q8')`, embedDefaultModel, embedDefaultDims),
		// Provider use: only the unused local name moves; vectors are kept.
		fmt.Sprintf(`UPDATE embed_settings SET model = '%s', dims = %d WHERE provider = 'inference' AND model NOT IN
  ('granite-embedding-97m-multilingual-r2-q8', 'granite-embedding-small-english-r2-q8', 'granite-embedding-english-r2-q8')`, embedDefaultModel, embedDefaultDims),
		`PRAGMA user_version = 45`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 45: %w", err)
		}
	}
	return nil
}
