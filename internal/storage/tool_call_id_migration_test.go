// Tests for adding durable tool-call IDs without changing existing transcripts.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestToolCallIDMigrationPreservesLegacyTurns upgrades a version-eight transcript.
func TestToolCallIDMigrationPreservesLegacyTurns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-calls.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('conversation', 'date');
		INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
			VALUES ('conversation', 'call', 'list', '{}', 'date'),
			('conversation', 'tool', 'list', 'result', 'date')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`ALTER TABLE conversation_turns DROP COLUMN tool_call_id;
		PRAGMA user_version = 8`); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	var version int
	if err := migrated.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("migrated schema version: %d, %v", version, err)
	}
	rows, err := migrated.Query(`SELECT kind, content, tool_call_id FROM conversation_turns ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := [][2]string{{"call", "{}"}, {"tool", "result"}}
	for _, expected := range want {
		var kind, content, callID string
		if !rows.Next() {
			t.Fatalf("missing legacy turn %q", expected[0])
		}
		if err := rows.Scan(&kind, &content, &callID); err != nil {
			t.Fatal(err)
		}
		if kind != expected[0] || content != expected[1] || callID != "" {
			t.Fatalf("legacy turn changed: %q %q %q", kind, content, callID)
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("unexpected extra legacy turn: %v", rows.Err())
	}
}

// TestToolCallIDMigrationRejectsIncompatibleColumn refuses to trust the column name alone.
func TestToolCallIDMigrationRejectsIncompatibleColumn(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "incompatible-calls.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE conversation_turns DROP COLUMN tool_call_id;
		ALTER TABLE conversation_turns ADD COLUMN tool_call_id INTEGER;
		PRAGMA user_version = 8`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if migrated, err := Open(ctx, path); err == nil {
		migrated.Close()
		t.Fatal("incompatible tool-call ID column accepted")
	}
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	var version int
	var dataType string
	if err := legacy.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("failed migration advanced version: %d, %v", version, err)
	}
	if err := legacy.QueryRow(`SELECT type FROM pragma_table_info('conversation_turns')
		WHERE name = 'tool_call_id'`).Scan(&dataType); err != nil || dataType != "INTEGER" {
		t.Fatalf("failed migration changed incompatible column: %q, %v", dataType, err)
	}
}
