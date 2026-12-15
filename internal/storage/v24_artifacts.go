// This file adds the version 24 schema: artifacts, the images and audio clips
// a worker produces. See docs/artifacts.md.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// artifactsTable is the one definition of the artifacts table. The database
// repeats the rules the artifacts package enforces in Go, so a bug or a manual
// edit cannot store an unlisted type (the list has no SVG or HTML), an empty
// body or a size that disagrees with the bytes. Raising the size cap needs no
// schema change; the allow-list does, on purpose.
var artifactsTable = auxiliaryTable{"artifacts", `CREATE TABLE artifacts (
 id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 1 AND 64),
 worker_id TEXT NOT NULL REFERENCES workers(id),
 result_id TEXT NOT NULL REFERENCES results(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('image', 'audio')),
 mime TEXT NOT NULL CHECK(mime IN ('image/png', 'image/jpeg', 'image/webp', 'image/gif',
  'audio/mpeg', 'audio/wav', 'audio/ogg', 'audio/flac', 'audio/aac', 'audio/mp4')),
 size INTEGER NOT NULL CHECK(size >= 1),
 sha256 TEXT NOT NULL CHECK(length(sha256) = 64),
 alt TEXT NOT NULL DEFAULT '' CHECK(length(CAST(alt AS BLOB)) <= 512),
 data BLOB NOT NULL CHECK(typeof(data) = 'blob' AND length(data) = size),
 created_at TEXT NOT NULL
)`}

// migrateV24 adds the artifacts table and its indexes. Existing data is not
// touched, and the step can be repeated safely.
func migrateV24(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{artifactsTable}, version >= 24); err != nil {
		return fmt.Errorf("migrate to version 24: %w", err)
	}
	if version >= 24 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS artifacts_worker ON artifacts(worker_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS artifacts_result ON artifacts(result_id)`,
		"PRAGMA user_version = 24",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 24: %w", err)
		}
	}
	return nil
}
