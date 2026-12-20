// This file tests the bounded files reference schema and its instance lifecycle.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestV61FileReferencesAreScopedAndCascade verifies file IDs cannot outlive their instance.
func TestV61FileReferencesAreScopedAndCascade(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "references.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	digest := strings.Repeat("d", 32)
	if _, err := db.ExecContext(ctx, `INSERT INTO plugins
		(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('files-plugin', '1.0.0', 'files', CAST(? AS BLOB), 'source', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO plugin_instances
		(id, plugin_id, plugin_version, name, enabled, deletable, settings_json, approved_digest, created_at, updated_at)
		VALUES ('files-instance', 'files-plugin', '1.0.0', 'Files', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO file_references
		(id, instance_id, plugin_id, plugin_version, kind, locator, name, size, modified_at, etag, expires_at, created_at)
		VALUES ('abcdefghijklmnopqrstuv', 'files-instance', 'files-plugin', '1.0.0',
			'file', '../private', 'report.txt', 12, '', 'tag', 9999999999, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO file_references
		(id, instance_id, plugin_id, plugin_version, kind, locator, name, size, modified_at, etag, expires_at, created_at)
		VALUES ('not-an-opaque-id', 'files-instance', 'files-plugin', '1.0.0',
			'file', 'locator', 'report.txt', 12, '', 'tag', 9999999999, 1)`); err == nil {
		t.Fatal("invalid public reference ID was accepted")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM plugin_instances WHERE id = 'files-instance'`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_references`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("references after instance deletion = %d, %v", count, err)
	}
}

// TestV61RejectsIncompatibleReferenceSchema leaves a partial custom table untouched.
func TestV61RejectsIncompatibleReferenceSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bad-references.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP INDEX file_references_expiry`,
		`DROP INDEX file_references_instance_expiry`,
		`DROP TABLE file_references`,
		`CREATE TABLE file_references(id TEXT)`,
		`PRAGMA user_version = 60`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("expected an incompatible reference schema to fail closed")
	}
	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 60 {
		t.Fatalf("schema version after failed migration = %d, %v", version, err)
	}
	var definition string
	if err := raw.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='file_references'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if definition != `CREATE TABLE file_references(id TEXT)` {
		t.Fatalf("incompatible reference table was changed: %q", definition)
	}
}
