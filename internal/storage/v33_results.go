// This file adds the version 33 schema step: worker results move onto the
// content store. Each result becomes a content item (kind "result", ref = the
// result id) and each of its chunks is copied unchanged, so chunk numbers that
// agents have already seen stay valid. The old result chunk tables are then
// dropped, and a trigger removes a result's content when the result is deleted.
package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// copyBatch is how many chunks are copied per round trip, so the copy never
// holds a large result set open while it writes.
const copyBatch = 500

// migrateV33 copies existing results into the content tables, drops the old
// chunk tables and adds the delete trigger. It can be repeated safely.
func migrateV33(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 33 {
		return nil
	}
	var old int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'result_chunks'`).Scan(&old); err != nil {
		return fmt.Errorf("check result chunks: %w", err)
	}
	if old == 1 {
		if err := copyResults(ctx, tx); err != nil {
			return err
		}
		for _, stmt := range []string{
			`DROP TRIGGER IF EXISTS result_chunks_insert`,
			`DROP TRIGGER IF EXISTS result_chunks_delete`,
			`DROP TABLE IF EXISTS result_chunks_fts`,
			`DROP TABLE result_chunks`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("drop old result chunks: %w", err)
			}
		}
	}
	// Deleting a result (a purge, or a cascade) must not leave searchable text.
	if _, err := tx.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS results_content_delete AFTER DELETE ON results BEGIN
 DELETE FROM content_items WHERE kind = 'result' AND ref = old.id;
END`); err != nil {
		return fmt.Errorf("create result delete trigger: %w", err)
	}
	_, err := tx.ExecContext(ctx, `PRAGMA user_version = 33`)
	return err
}

// copyResults writes one content item per result and one content chunk per
// result chunk. Embedding state starts as pending.
func copyResults(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO content_items(kind, ref, title, bytes, chunk_count, truncated, created_at)
		SELECT 'result', id, tool, bytes, chunk_count, truncated, created_at FROM results`); err != nil {
		return fmt.Errorf("copy results: %w", err)
	}
	after := int64(0)
	for {
		type row struct {
			id     int64
			result string
			number int
			text   string
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, result_id, number, content FROM result_chunks WHERE id > ? ORDER BY id LIMIT ?`, after, copyBatch)
		if err != nil {
			return fmt.Errorf("read result chunks: %w", err)
		}
		var batch []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.result, &r.number, &r.text); err != nil {
				rows.Close()
				return fmt.Errorf("scan result chunk: %w", err)
			}
			batch = append(batch, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return fmt.Errorf("iterate result chunks: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		for _, r := range batch {
			sum := sha256.Sum256([]byte(r.text))
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO content_chunks(item_id, number, text, hash)
				SELECT id, ?, ?, ? FROM content_items WHERE kind = 'result' AND ref = ?`,
				r.number, r.text, hex.EncodeToString(sum[:]), r.result); err != nil {
				return fmt.Errorf("copy result chunk: %w", err)
			}
			after = r.id
		}
	}
}
