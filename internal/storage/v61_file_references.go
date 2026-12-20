// This migration adds the bounded opaque-reference cache for the files adapter.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var fileReferenceTables = []auxiliaryTable{
	{"file_references", `CREATE TABLE file_references (
 id TEXT PRIMARY KEY NOT NULL CHECK(length(id) = 22 AND id NOT GLOB '*[^A-Za-z0-9_-]*'),
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 plugin_id TEXT NOT NULL CHECK(length(CAST(plugin_id AS BLOB)) BETWEEN 1 AND 128),
 plugin_version TEXT NOT NULL CHECK(length(CAST(plugin_version AS BLOB)) BETWEEN 1 AND 128),
 kind TEXT NOT NULL CHECK(kind IN ('file', 'folder', 'cursor')),
 locator TEXT NOT NULL CHECK(typeof(locator) = 'text' AND length(CAST(locator AS BLOB)) BETWEEN 1 AND 4096),
 name TEXT NOT NULL CHECK(typeof(name) = 'text' AND length(CAST(name AS BLOB)) <= 255),
 size INTEGER CHECK(size IS NULL OR (typeof(size) = 'integer' AND size >= 0)),
 modified_at TEXT NOT NULL CHECK(typeof(modified_at) = 'text' AND length(CAST(modified_at AS BLOB)) <= 64),
 etag TEXT NOT NULL CHECK(typeof(etag) = 'text' AND length(CAST(etag AS BLOB)) <= 256),
 expires_at INTEGER NOT NULL CHECK(typeof(expires_at) = 'integer'),
 created_at INTEGER NOT NULL CHECK(typeof(created_at) = 'integer')
)`},
}

var fileReferenceIndexes = []struct {
	name string
	ddl  string
}{
	{"file_references_expiry", `CREATE INDEX file_references_expiry ON file_references(expires_at)`},
	{"file_references_instance_expiry", `CREATE INDEX file_references_instance_expiry ON file_references(instance_id, expires_at)`},
}

// migrateV61 installs and validates the expiring file-reference table and indexes.
func migrateV61(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, fileReferenceTables, version >= 61); err != nil {
		return fmt.Errorf("install file references: %w", err)
	}
	for _, index := range fileReferenceIndexes {
		if err := installFileReferenceIndex(ctx, tx, index.name, index.ddl, version >= 61); err != nil {
			return err
		}
	}
	if version < 61 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 61`); err != nil {
			return fmt.Errorf("set schema version 61: %w", err)
		}
	}
	return nil
}

// installFileReferenceIndex creates an absent migration index and validates it on later opens.
func installFileReferenceIndex(ctx context.Context, tx *sql.Tx, name, ddl string, required bool) error {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		if required {
			return fmt.Errorf("missing file reference index %s", name)
		}
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("create file reference index %s: %w", name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect file reference index %s: %w", name, err)
	}
	if normalizeSchema(definition) != normalizeSchema(ddl) {
		return fmt.Errorf("incompatible file reference index %s", name)
	}
	return nil
}
