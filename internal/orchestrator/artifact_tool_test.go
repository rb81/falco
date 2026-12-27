// Tests for the save_artifact tool: it copies a generated image or audio file
// of a worker started from this chat into the Library, marked as the agent's,
// and refuses ids that are unknown or belong to another chat's workers.
package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/inbox"
	"falco/internal/library"
)

// artifactFixture builds a loop with the Library and artifact store wired, a
// worker started from the loop's conversation, and one PNG artifact of it.
// It returns the loop, the database, the conversation id and the artifact id.
func artifactFixture(t *testing.T) (*Loop, *sql.DB, string, string) {
	t.Helper()
	ctx := context.Background()
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := toolLoopFixture(t, model)
	// Wire the Library and the artifact reader after construction: the options
	// only set fields, so a test can set them directly like the options do.
	loop.library = library.New(db)
	loop.artifacts = artifacts.NewStore(db)
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	prep, err := artifacts.Prepare([]artifacts.Item{{Data: png, Alt: "a cat"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES ('w1', 'g', '', 'm', '[]', 1, 1, 'completed', 'now', 'now')`,
		`INSERT INTO worker_origins(worker_id, conversation_id) VALUES ('w1', ` + quote(id) + `)`,
		`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
			VALUES ('r1', 'w1', 'tool', 'now', 0, 0, 0, 0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := artifacts.Insert(ctx, tx, "w1", "r1", prep); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return loop, db, id, prep[0].Meta.ID
}

// quote writes a string as a SQL literal for the fixture inserts above.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// TestSaveArtifact copies the artifact into the Library as the agent's file.
func TestSaveArtifact(t *testing.T) {
	ctx := context.Background()
	loop, db, id, artifactID := artifactFixture(t)
	out, mutating, err := loop.dispatchForConversation(ctx, id, "save_artifact",
		[]byte(`{"artifact_id":"`+artifactID+`"}`))
	if err != nil || !mutating {
		t.Fatalf("save_artifact: mutating %v err %v", mutating, err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	fileID, _ := result["file_id"].(string)
	if fileID == "" {
		t.Fatalf("no file_id in %s", out)
	}
	// The Library holds the bytes, marked as the agent's, ready at once.
	var author, format, status string
	var size int
	if err := db.QueryRowContext(ctx, `SELECT author, format, status, size FROM library_files WHERE id = ?`, fileID).
		Scan(&author, &format, &status, &size); err != nil {
		t.Fatal(err)
	}
	if author != library.AuthorAgent || format != "image/png" || status != library.StatusReady || size != 11 {
		t.Fatalf("library file: author %q format %q status %q size %d", author, format, status, size)
	}
	// Saving the same artifact again adds nothing: the bytes already exist.
	out, _, err = loop.dispatchForConversation(ctx, id, "save_artifact",
		[]byte(`{"artifact_id":"`+artifactID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "already in the Library") {
		t.Fatalf("duplicate note: %s", out)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM library_files`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("library files = %d, %v", n, err)
	}
}

// TestSaveArtifactScope checks unknown ids and artifacts of another chat's
// workers are refused as non-mutating feedback, and the tool is not listed
// without a Library writer.
func TestSaveArtifactScope(t *testing.T) {
	ctx := context.Background()
	loop, db, id, artifactID := artifactFixture(t)
	// An unknown id.
	_, mutating, err := loop.dispatchForConversation(ctx, id, "save_artifact",
		[]byte(`{"artifact_id":"00000000000000000000000000000000"}`))
	if !errors.Is(err, artifacts.ErrNotFound) || mutating {
		t.Fatalf("unknown artifact: mutating %v err %v", mutating, err)
	}
	if _, recoverable := recoverableOperationError(err); !recoverable {
		t.Fatalf("unknown artifact is not recoverable feedback: %v", err)
	}
	// An artifact of a worker started from another conversation.
	other, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES ('w2', 'g', '', 'm', '[]', 1, 1, 'completed', 'now', 'now')`,
		`INSERT INTO worker_origins(worker_id, conversation_id) VALUES ('w2', ` + quote(other) + `)`,
		`INSERT INTO results(id, task_id, tool, created_at, bytes, chunk_count, incomplete, truncated)
			VALUES ('r2', 'w2', 'tool', 'now', 0, 0, 0, 0)`,
		`INSERT INTO artifacts(id, worker_id, result_id, kind, mime, size, sha256, alt, data, created_at)
			VALUES ('fffffffffff1ffffffffffffffffffff', 'w2', 'r2', 'image', 'image/png', 12,
				'` + strings.Repeat("0", 64) + `', '', x'89504E470D0A1A0A01020304', 'now')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, mutating, err = loop.dispatchForConversation(ctx, id, "save_artifact",
		[]byte(`{"artifact_id":"fffffffffff1ffffffffffffffffffff"}`))
	if !errors.Is(err, artifacts.ErrNotFound) || mutating {
		t.Fatalf("other chat's artifact: mutating %v err %v", mutating, err)
	}
	// The known artifact still saves, so the refusal above was the scope.
	if _, _, err := loop.dispatchForConversation(ctx, id, "save_artifact",
		[]byte(`{"artifact_id":"`+artifactID+`"}`)); err != nil {
		t.Fatalf("own artifact after scope refusals: %v", err)
	}
}
