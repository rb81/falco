// These tests cover migration of existing worker and inbox data to handoff storage.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestHandoffMigrationPreservesHistory upgrades an existing version-seven database.
func TestHandoffMigrationPreservesHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migration.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	_, err = db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('conversation', 'date');
		INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
		VALUES ('worker', 'goal', '', 'model', '[]', 1, 1, 'queued', 'date', 'date');
		INSERT INTO inbox_messages(worker_id, content, created_at, delivered) VALUES ('worker', 'old guidance', 'date', 1);
		INSERT INTO inbox_messages(conversation_id, content, created_at) VALUES ('conversation', 'old message', 'date');
		DROP TABLE worker_handoffs; DROP TABLE worker_origins; PRAGMA user_version=7;`)
	if err != nil {
		t.Fatal(err)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, workers, messages, origins int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM workers WHERE id='worker' AND status='queued'`).Scan(&workers); err != nil || workers != 1 {
		t.Fatalf("worker: %d %v", workers, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM inbox_messages WHERE content IN ('old guidance', 'old message')`).Scan(&messages); err != nil || messages != 2 {
		t.Fatalf("history: %d %v", messages, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM worker_origins`).Scan(&origins); err != nil || origins != 0 {
		t.Fatalf("invented origins: %d %v", origins, err)
	}
}

// TestHandoffMigrationRollback rejects a conflicting table without changing version-seven data.
func TestHandoffMigrationRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "conflict.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE worker_handoffs; DROP TABLE worker_origins;
		CREATE TABLE worker_origins(unexpected TEXT); PRAGMA user_version=7;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if opened, err := Open(ctx, path); err == nil {
		opened.Close()
		t.Fatal("incompatible handoff schema accepted")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version, count int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 7 {
		t.Fatalf("version changed: %d %v", version, err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='worker_handoffs'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed migration left a table: %d %v", count, err)
	}
}
