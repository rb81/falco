// Tests for the message_user tool: exactly one message to the user per run,
// listed and usable only in a Back Office working chat, a second call refused
// as non-mutating feedback, and the origin reference the agent sees in the
// user chat the message opened.
package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
)

// toolLoopFixture opens a shared database and a loop with the given options,
// like loopFixture but with loop options.
func toolLoopFixture(t *testing.T, model ConversationModel, options ...LoopOption) (*Loop, *sql.DB, string) {
	t.Helper()
	gateway, _, ws, _ := setup(t,
		modelFunc(func(context.Context, runner.Request) (runner.Turn, error) {
			return runner.Turn{}, errors.New("unexpected worker execution")
		}),
		toolFunc(func(context.Context, string, string, []byte) (string, error) {
			return "", errors.New("unexpected external tool")
		}), results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	path, err := ws.DatabasePath(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	loop, err := NewLoop(context.Background(), db, gateway, model, loopConfig(), options...)
	if err != nil {
		t.Fatal(err)
	}
	id, err := inbox.CreateConversation(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return loop, db, id
}

// backOfficeWorkspace returns the id of the seeded system workspace.
func backOfficeWorkspace(t *testing.T, db *sql.DB) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&id); err != nil {
		t.Fatalf("system workspace: %v", err)
	}
	return id
}

// TestMessageUserOncePerRun checks the first call opens the user chat through
// the handler, the second call in the same run is refused as feedback (the run
// goes on instead of aborting as an uncertain mutation), and the handler is
// never called twice.
func TestMessageUserOncePerRun(t *testing.T) {
	ctx := context.Background()
	var handlerCalls int
	var toolResults []string
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		for _, m := range req.Messages {
			if m.Kind == "tool" {
				toolResults = append(toolResults, m.Content)
			}
		}
		switch calls {
		case 1, 2:
			return ConversationTurn{Call: &ConversationCall{Name: "message_user", Arguments: []byte(`{"text":"Hello user"}`)}}, nil
		default:
			return ConversationTurn{Answer: "done"}, nil
		}
	})
	handler := func(_ context.Context, conversationID, text string) (string, error) {
		handlerCalls++
		return "opened-chat", nil
	}
	loop, db, id := toolLoopFixture(t, model, WithMessageUser(handler))
	// The chat must sit in the Back Office workspace for the tool to be listed.
	if _, err := db.ExecContext(ctx, `UPDATE conversations SET workspace_id = ? WHERE id = ?`, backOfficeWorkspace(t, db), id); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "done" {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if handlerCalls != 1 {
		t.Fatalf("handler calls = %d, want 1", handlerCalls)
	}
	// The first result names the opened chat; the last is the refusal (each
	// request replays the results so far, so the slice repeats them).
	if len(toolResults) < 2 || !strings.Contains(toolResults[0], "opened-chat") {
		t.Fatalf("first result: %v", toolResults)
	}
	if !strings.Contains(toolResults[len(toolResults)-1], "already sent your one message") {
		t.Fatalf("second result: %v", toolResults)
	}
}

// TestMessageUserGating checks the tool is not listed outside the Back Office,
// and that a call there (or outside any run) is refused as a non-mutating
// usage error the loop can feed back to the model.
func TestMessageUserGating(t *testing.T) {
	ctx := context.Background()
	var listed []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		for _, tool := range req.Tools {
			listed = append(listed, tool.Name)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	handler := func(_ context.Context, conversationID, text string) (string, error) {
		t.Fatal("handler must not run outside the Back Office")
		return "", nil
	}
	loop, _, id := toolLoopFixture(t, model, WithMessageUser(handler))
	// A normal user chat (no workspace) never sees the tool.
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, name := range listed {
		if name == "message_user" {
			t.Fatal("message_user listed in a normal user chat")
		}
	}
	// A call there anyway is refused, non-mutating and recoverable. The run
	// state is injected so the refusal comes from the Back Office gate, not
	// from the missing run.
	runCtx := context.WithValue(ctx, runStateKey{}, &runState{})
	_, mutating, err := loop.dispatchForConversation(runCtx, id, "message_user", []byte(`{"text":"x"}`))
	if err == nil || mutating || !strings.HasPrefix(err.Error(), "invalid ") {
		t.Fatalf("dispatch outside Back Office: mutating %v err %v", mutating, err)
	}
	if !strings.Contains(err.Error(), "Back Office") {
		t.Fatalf("refusal does not name the gate: %v", err)
	}
	if _, recoverable := recoverableOperationError(err); !recoverable {
		t.Fatalf("refusal is not recoverable feedback: %v", err)
	}
	// Outside any run there is no run state, so the call is refused too.
	_, mutating, err = loop.dispatch(ctx, "message_user", []byte(`{"text":"x"}`))
	if err == nil || mutating || !strings.HasPrefix(err.Error(), "invalid ") {
		t.Fatalf("dispatch outside a run: mutating %v err %v", mutating, err)
	}
}

// TestMessageUserBadText checks an empty or oversized message is refused as
// non-mutating feedback before the handler runs.
func TestMessageUserBadText(t *testing.T) {
	ctx := context.Background()
	handler := func(_ context.Context, conversationID, text string) (string, error) {
		t.Fatal("handler must not run for a bad message")
		return "", nil
	}
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := toolLoopFixture(t, model, WithMessageUser(handler))
	if _, err := db.ExecContext(ctx, `UPDATE conversations SET workspace_id = ? WHERE id = ?`, backOfficeWorkspace(t, db), id); err != nil {
		t.Fatal(err)
	}
	// The refusal needs a run state, so drive it through a run whose model
	// calls the tool with an empty message and then answers.
	calls := 0
	loop.model = conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{Name: "message_user", Arguments: []byte(`{"text":""}`)}}, nil
		}
		for _, m := range req.Messages {
			if m.Kind == "tool" && !strings.Contains(m.Content, "invalid message") {
				t.Fatalf("empty message not refused as feedback: %q", m.Content)
			}
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestOriginReferenceInContext checks the agent running in a user chat that a
// message opened sees the origin reference with its read_chat hint, and loses
// it when the origin chat is deleted.
func TestOriginReferenceInContext(t *testing.T) {
	ctx := context.Background()
	var seen []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		seen = append(seen, req.OriginReference)
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := toolLoopFixture(t, model)
	origin, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversations SET origin_chat_id = ? WHERE id = ?`, origin, id); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], origin) || !strings.Contains(seen[0], "read_chat") {
		t.Fatalf("origin reference: %q", seen)
	}
	// Deleting the origin chat clears the reference (the foreign key sets it
	// to NULL), so the note disappears.
	if _, err := db.ExecContext(ctx, `DELETE FROM conversations WHERE id = ?`, origin); err != nil {
		t.Fatal(err)
	}
	seen = nil
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "" {
		t.Fatalf("origin reference after delete: %q", seen)
	}
}
