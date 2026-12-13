// These tests cover creation, validation and rollback of editable instruction storage.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestInstructionsMigrationUpgradesVersionSix adds the bounded singleton table.
func TestInstructionsMigrationUpgradesVersionSix(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "version-six.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + inboxSchema + conversationSchema +
		legacyAuxiliarySchema + conversationSearchSchema + `
		INSERT INTO conversations VALUES('existing', 'date');
		PRAGMA user_version=6;`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, count int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version: %d, %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM agent_instructions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("new instructions rows: %d, %v", count, err)
	}
	if _, err := db.Exec(`INSERT INTO agent_instructions
		(id, personality, general_instructions) VALUES(1, 'saved', 'saved too')`); err != nil {
		t.Fatal(err)
	}
}

// TestInstructionsMigrationRollback keeps the old database unchanged on schema conflict.
func TestInstructionsMigrationRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rollback.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(resultsSchema + workersSchema + inboxSchema + conversationSchema +
		legacyAuxiliarySchema + `
		CREATE TABLE agent_instructions(id INTEGER PRIMARY KEY, personality TEXT);
		PRAGMA user_version=5;`); err != nil {
		t.Fatal(err)
	}
	var before, after string
	readSchema := `SELECT group_concat(type || ':' || name || ':' || coalesce(sql, ''), '|')
		FROM (SELECT type, name, sql FROM sqlite_master ORDER BY type, name)`
	if err := db.QueryRow(readSchema).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(ctx, path); err == nil {
		opened.Close()
		t.Fatal("incompatible instructions table accepted")
	}
	if err := db.QueryRow(readSchema).Scan(&after); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("schema version after rollback: %d, %v", version, err)
	}
	if before != after {
		t.Fatal("failed upgrade changed schema")
	}
}

// TestCurrentVersionRejectsMissingInstructions ensures current databases are not silently repaired.
func TestCurrentVersionRejectsMissingInstructions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "missing.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE agent_instructions`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(ctx, path); err == nil {
		opened.Close()
		t.Fatal("missing instructions table was silently recreated")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version, count int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version: %d, %v", version, err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='agent_instructions'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("missing table was recreated: %d, %v", count, err)
	}
}
