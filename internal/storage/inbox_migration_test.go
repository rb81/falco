// Tests for preserving guidance while migrating to the shared inbox.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"falco/internal/inbox"
)

// TestMigrationKeepsWorkerGuidance preserves IDs, order and delivery state.
func TestMigrationKeepsWorkerGuidance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workers.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + `
		INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls,
			max_seconds, status, created_at, updated_at)
		VALUES ('worker', 'goal', '', 'model', '[]', 1, 1, 'running', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO worker_guidance(id, worker_id, content, created_at, delivered) VALUES
			(5, 'worker', 'delivered', '2026-01-01T00:00:00Z', 1),
			(8, 'worker', 'pending', '2026-01-01T00:00:01Z', 0);
		PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	recipient := inbox.Worker("worker")
	history, err := inbox.History(ctx, db, recipient, 0, 10)
	if err != nil || len(history) != 2 || history[0].ID != 5 || !history[0].Delivered ||
		history[1].ID != 8 || history[1].Delivered {
		t.Fatalf("migrated history: %#v, %v", history, err)
	}
	if err := inbox.Acknowledge(ctx, db, recipient, 8); err != nil {
		t.Fatal(err)
	}
	next, err := inbox.Send(ctx, db, recipient, "new")
	if err != nil || next <= 8 {
		t.Fatalf("new guidance ID: %d, %v", next, err)
	}
}

// TestFailedMigrationRollsBack leaves the old schema intact on invalid data.
func TestFailedMigrationRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workers.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + `
		INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls,
			max_seconds, status, created_at, updated_at)
		VALUES ('worker', 'goal', '', 'model', '[]', 1, 1, 'queued', '', '');
		INSERT INTO worker_guidance(worker_id, content, created_at, delivered)
		VALUES ('worker', 'invalid', '', 2);
		PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(context.Background(), path); err == nil {
		db.Close()
		t.Fatal("invalid migration succeeded")
	}
	old, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	var version, count int
	if err := old.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after rollback: %d, %v", version, err)
	}
	if err := old.QueryRow("SELECT count(*) FROM worker_guidance").Scan(&count); err != nil || count != 1 {
		t.Fatalf("guidance after rollback: %d, %v", count, err)
	}
}
