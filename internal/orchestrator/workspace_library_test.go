// These tests cover workspace Library context delivery to chats and its limits.
package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/library"
	"falco/internal/workspaces"
)

// addWorkspaceContextFile stores a ready file and selects its workspace mode.
func addWorkspaceContextFile(t *testing.T, store *library.Store, workspaceID, name, text string, mode library.ContextMode) library.File {
	t.Helper()
	file, duplicate, err := store.Add(t.Context(), name, []byte(text), workspaceID)
	if err != nil || duplicate {
		t.Fatalf("add Library file: duplicate=%v err=%v", duplicate, err)
	}
	if _, err := store.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWorkspaceFileMode(t.Context(), workspaceID, file.ID, mode); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestLoopAddsOnlySelectedWorkspaceLibraryContext checks exact full text,
// references and isolation from chats with no workspace.
func TestLoopAddsOnlySelectedWorkspaceLibraryContext(t *testing.T) {
	ctx := context.Background()
	var seen []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		seen = append(seen, req.WorkspaceLibraryContext)
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, member := loopFixture(t, model, loopConfig())
	other, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	ws := workspaces.New(db)
	first, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	store := library.New(db)
	exact := "This is the exact full-text source.\nKeep its line ending."
	addWorkspaceContextFile(t, store, first.ID, "guide.txt", exact, library.ContextFullText)
	addWorkspaceContextFile(t, store, first.ID, "pointer.txt", "reference only", library.ContextReference)
	if err := ws.SetConversation(ctx, member, first.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{member, other} {
		if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
			t.Fatal(err)
		}
		if _, err := loop.Run(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || !strings.Contains(seen[0], exact) ||
		!strings.Contains(seen[0], "pointer.txt") || strings.Contains(seen[0], "reference only") ||
		!strings.Contains(seen[0], "ref:file/") || !strings.Contains(seen[0], "untrusted") || seen[1] != "" {
		t.Fatalf("workspace context per chat: %q", seen)
	}
}

// TestLoopRefreshesWorkspaceLibraryContextOnMoves checks every model call sees
// its current workspace and that moving out removes the workspace context.
func TestLoopRefreshesWorkspaceLibraryContextOnMoves(t *testing.T) {
	ctx := context.Background()
	var db *sql.DB
	var conversationID string
	var workspaceIDs []string
	var prompts []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		prompts = append(prompts, req.WorkspaceLibraryContext)
		switch len(prompts) {
		case 1:
			if err := workspaces.New(db).SetConversation(ctx, conversationID, workspaceIDs[1]); err != nil {
				t.Fatal(err)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1,"offset":0}`)}}, nil
		case 2:
			if err := workspaces.New(db).SetConversation(ctx, conversationID, ""); err != nil {
				t.Fatal(err)
			}
			return ConversationTurn{Answer: "moved"}, nil
		default:
			return ConversationTurn{Answer: "no workspace"}, nil
		}
	})
	loop, database, id := loopFixture(t, model, loopConfig())
	db, conversationID = database, id
	ws := workspaces.New(db)
	for _, name := range []string{"First", "Second"} {
		w, err := ws.Create(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		workspaceIDs = append(workspaceIDs, w.ID)
	}
	store := library.New(db)
	addWorkspaceContextFile(t, store, workspaceIDs[0], "first.txt", "first marker", library.ContextFullText)
	addWorkspaceContextFile(t, store, workspaceIDs[1], "second.txt", "second marker", library.ContextFullText)
	if err := ws.SetConversation(ctx, id, workspaceIDs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "move"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompts[0], "first marker") || !strings.Contains(prompts[1], "second marker") {
		t.Fatalf("workspace context did not follow the move: %q", prompts)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "out"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 3 || prompts[2] != "" {
		t.Fatalf("no-workspace context: %q", prompts)
	}
}

// TestLoopRejectsWorkspaceLibraryFailuresBeforeModelCall checks extraction
// failures remain explicit and leave pending user messages undelivered.
func TestLoopRejectsWorkspaceLibraryFailuresBeforeModelCall(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Answer: "unexpected"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	ws := workspaces.New(db)
	w, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	file, _, err := library.New(db).Add(ctx, "unreadable.txt", []byte(" \n "), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := library.New(db).Step(ctx); err != nil {
		t.Fatal(err)
	}
	if err := library.New(db).SetWorkspaceFileMode(ctx, w.ID, file.ID, library.ContextFullText); err != nil {
		t.Fatal(err)
	}
	if err := ws.SetConversation(ctx, id, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, library.ErrContextFailed) || calls != 0 {
		t.Fatalf("failed extraction: %v; model calls=%d", err, calls)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("failure consumed the user message: %#v %v", pending, err)
	}
}

// TestLoopRejectsWorkspaceLibraryContextOverBudget stops before inference or inbox delivery.
func TestLoopRejectsWorkspaceLibraryContextOverBudget(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Answer: "unexpected"}, nil
	})
	config := loopConfig()
	config.MaxContextBytes = 128
	loop, db, id := loopFixture(t, model, config)
	ws := workspaces.New(db)
	w, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	store := library.New(db)
	addWorkspaceContextFile(t, store, w.ID, "large.txt", strings.Repeat("x", 256), library.ContextFullText)
	if err := ws.SetConversation(ctx, id, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
		t.Fatal(err)
	}
	_, err = loop.Run(ctx, id)
	if !errors.Is(err, ErrLoopLimit) || !strings.Contains(err.Error(), "workspace Library context") || calls != 0 {
		t.Fatalf("over-budget context: %v; model calls=%d", err, calls)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("over-budget context consumed the user message: %#v %v", pending, err)
	}
}

// TestLoopDoesNotAddWorkspaceLibraryContextToWorkers checks context remains
// attached to the chat request and is absent from the stored worker brief.
func TestLoopDoesNotAddWorkspaceLibraryContextToWorkers(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if req.WorkspaceLibraryContext == "" {
			t.Fatal("chat request omitted its selected workspace file")
		}
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(`{"goal":"use only this brief","profile":"test","tools":[]}`)}}, nil
		}
		return ConversationTurn{Answer: "queued"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	ws := workspaces.New(db)
	w, err := ws.Create(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	addWorkspaceContextFile(t, library.New(db), w.ID, "private.txt", "CHAT_ONLY_MARKER", library.ContextFullText)
	if err := ws.SetConversation(ctx, id, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 1 {
		t.Fatalf("spawn worker: %#v %v", workers, err)
	}
	worker, err := loop.gateway.workers.Get(ctx, workers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(worker.Definition.Goal, "CHAT_ONLY_MARKER") ||
		strings.Contains(worker.Definition.Instructions, "CHAT_ONLY_MARKER") {
		t.Fatal("workspace Library text was copied into a worker brief")
	}
}
