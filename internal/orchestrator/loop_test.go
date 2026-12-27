// Tests for the bounded durable orchestrator model loop.
package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/toolcallid"
	"falco/internal/workspaces"
)

// conversationModelFunc adapts a function to the conversation model.
type conversationModelFunc func(context.Context, ConversationRequest) (ConversationTurn, error)

// Next invokes the deterministic model used by a test.
func (f conversationModelFunc) Next(ctx context.Context, req ConversationRequest) (ConversationTurn, error) {
	return f(ctx, req)
}

// loopFixture opens a shared database and a gateway with inert worker doubles.
func loopFixture(t *testing.T, model ConversationModel, config LoopConfig) (*Loop, *sql.DB, string) {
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
	loop, err := NewLoop(context.Background(), db, gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	id, err := inbox.CreateConversation(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return loop, db, id
}

// loopConfig supplies small but practical limits for deterministic tests.
func loopConfig() LoopConfig {
	return LoopConfig{MaxModelCalls: 10, MaxToolCalls: 5, MaxSeconds: 5,
		MaxMessages: 100, MaxContextBytes: 32768, LoopThreshold: 3}
}

// TestLoopInterruptionAndRestart checks stale actions, ordered delivery and durability.
func TestLoopInterruptionAndRestart(t *testing.T) {
	ctx := context.Background()
	var db *sql.DB
	var id string
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		switch calls {
		case 1:
			if len(req.Messages) != 1 || req.Messages[0].Content != "first" {
				t.Fatalf("initial context: %#v", req.Messages)
			}
			for _, text := range []string{"second", "third"} {
				if _, err := inbox.Send(ctx, db, inbox.Conversation(id), text); err != nil {
					t.Fatal(err)
				}
			}
			return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(`{"goal":"stale"}`)}}, nil
		case 2:
			if len(req.Messages) != 3 || req.Messages[1].Content != "second" || req.Messages[2].Content != "third" {
				t.Fatalf("interrupted context: %#v", req.Messages)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(`{"goal":"research","profile":"test","tools":[]}`)}}, nil
		case 3:
			if len(req.Messages) != 5 || req.Messages[3].Kind != "call" || req.Messages[4].Kind != "tool" {
				t.Fatalf("operation context: %#v", req.Messages)
			}
			var worker struct{ ID string }
			if err := json.Unmarshal([]byte(req.Messages[4].Content), &worker); err != nil || worker.ID == "" {
				t.Fatalf("worker result: %s (%v)", req.Messages[4].Content, err)
			}
			return ConversationTurn{Answer: "Worker queued."}, nil
		default:
			if len(req.Messages) != 7 || req.Messages[5].Content != "Worker queued." || req.Messages[6].Content != "next" {
				t.Fatalf("reopened context: %#v", req.Messages)
			}
			return ConversationTurn{Answer: "Continuing."}, nil
		}
	})
	loop, database, conversation := loopFixture(t, model, loopConfig())
	db, id = database, conversation
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "first"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Worker queued." {
		t.Fatalf("first run: %q, %v", answer, err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 1 || workers[0].Goal != "research" {
		t.Fatalf("stale action executed: %#v, %v", workers, err)
	}
	history, err := inbox.History(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(history) != 3 || !history[0].Delivered || !history[1].Delivered || !history[2].Delivered {
		t.Fatalf("inbox delivery: %#v, %v", history, err)
	}
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	loop, err = NewLoop(ctx, db, loop.gateway, model, loopConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "next"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Continuing." {
		t.Fatalf("second run: %q, %v", answer, err)
	}
	messages, err := loop.History(ctx, id, 0, 100)
	if err != nil || len(messages) != 8 || messages[0].InboxID != history[0].ID {
		t.Fatalf("durable transcript: %#v, %v", messages, err)
	}
}

// TestToolCallIDSurvivesRestart reloads a completed provider call from durable history.
func TestToolCallIDSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	turns := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		turns++
		if turns == 1 {
			return ConversationTurn{Call: &ConversationCall{
				ToolCallID: "provider-conversation-call",
				Name:       "list",
				Arguments:  []byte(`{"limit":1,"offset":0}`),
			}}, nil
		}
		if len(req.Messages) < 3 || req.Messages[1].Kind != "call" || req.Messages[2].Kind != "tool" ||
			req.Messages[1].ToolCallID != "provider-conversation-call" ||
			req.Messages[2].ToolCallID != "provider-conversation-call" {
			t.Fatalf("call ID was not paired before restart: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "first question"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" {
		t.Fatalf("initial run: %q, %v", answer, err)
	}
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restartedModel := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		var callID, resultID string
		for _, message := range req.Messages {
			if message.Kind == "call" {
				callID = message.ToolCallID
			}
			if message.Kind == "tool" {
				resultID = message.ToolCallID
			}
		}
		if callID != "provider-conversation-call" || resultID != callID {
			t.Fatalf("provider ID changed after restart: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "continued"}, nil
	})
	restarted, err := NewLoop(ctx, reopened, loop.gateway, restartedModel, loop.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, reopened, inbox.Conversation(id), "second question"); err != nil {
		t.Fatal(err)
	}
	if answer, err := restarted.Run(ctx, id); err != nil || answer != "continued" {
		t.Fatalf("restarted run: %q, %v", answer, err)
	}
}

// TestInjectedCallsWithoutIDsUseDistinctLocalIDs keeps deterministic models compatible.
func TestInjectedCallsAndFallbacksStayDistinct(t *testing.T) {
	ctx := context.Background()
	turns := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		turns++
		switch turns {
		case 1:
			return ConversationTurn{Call: &ConversationCall{
				ToolCallID: "falco-turn-3", Name: "list", Arguments: []byte(`{"limit":1}`),
			}}, nil
		case 2:
			if len(req.Messages) != 2 || req.Messages[0].ToolCallID != "falco-turn-3" ||
				req.Messages[1].ToolCallID != "falco-turn-3" {
				t.Fatalf("provider call pair: %#v", req.Messages)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":2}`)}}, nil
		default:
			if len(req.Messages) != 4 || req.Messages[2].ToolCallID != "falco-turn-3-local-1" ||
				req.Messages[3].ToolCallID != "falco-turn-3-local-1" ||
				req.Messages[0].ToolCallID == req.Messages[2].ToolCallID {
				t.Fatalf("fallback IDs crossed call turns: %#v", req.Messages)
			}
			return ConversationTurn{Answer: "done"}, nil
		}
	})
	loop, _, id := loopFixture(t, model, loopConfig())
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" {
		t.Fatalf("run without model IDs: %q, %v", answer, err)
	}
}

// TestConversationRejectsRepeatedProviderIDBeforeDispatch avoids an ambiguous transcript.
func TestConversationRejectsRepeatedProviderIDBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	turns := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		turns++
		return ConversationTurn{Call: &ConversationCall{
			ToolCallID: "same-provider-id",
			Name:       "spawn",
			Arguments:  []byte(fmt.Sprintf(`{"goal":"worker-%d","profile":"test","tools":[]}`, turns)),
		}}, nil
	})
	loop, _, id := loopFixture(t, model, loopConfig())
	if _, err := loop.Run(ctx, id); !errors.Is(err, toolcallid.ErrCollision) {
		t.Fatalf("repeated provider ID accepted: %v", err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 1 {
		t.Fatalf("second colliding call was dispatched: %#v, %v", workers, err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || history[0].ToolCallID != "same-provider-id" ||
		history[1].ToolCallID != "same-provider-id" {
		t.Fatalf("colliding call changed history: %#v, %v", history, err)
	}
}

// TestConversationRejectsProviderIDMatchingLegacyFallback preserves old rows and rejects ambiguity.
func TestConversationRejectsProviderIDMatchingLegacyFallback(t *testing.T) {
	ctx := context.Background()
	const legacyTurnID = 100
	fallback := fmt.Sprintf("falco-turn-%d", legacyTurnID)
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		if len(req.Messages) != 2 || req.Messages[0].ToolCallID != fallback ||
			req.Messages[1].ToolCallID != fallback {
			t.Fatalf("legacy fallback was not supplied to model: %#v", req.Messages)
		}
		return ConversationTurn{Call: &ConversationCall{
			ToolCallID: fallback,
			Name:       "spawn",
			Arguments:  []byte(`{"goal":"new worker","profile":"test","tools":[]}`),
		}}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(id, conversation_id, kind, name, content, created_at)
		VALUES (?, ?, 'call', 'list', '{}', 'date'),
			(?, ?, 'tool', 'list', 'legacy result', 'date')`, legacyTurnID, id, legacyTurnID+1, id); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, toolcallid.ErrCollision) {
		t.Fatalf("provider ID matching the legacy fallback accepted: %v", err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 0 {
		t.Fatalf("colliding provider call was dispatched: %#v, %v", workers, err)
	}
	var persistedIDs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_turns
		WHERE id IN (?, ?) AND tool_call_id != ''`, legacyTurnID, legacyTurnID+1).Scan(&persistedIDs); err != nil || persistedIDs != 0 {
		t.Fatalf("legacy transcript was rewritten: %d, %v", persistedIDs, err)
	}
}

// TestLoopExclusiveClaim prevents two loop instances from processing one inbox.
func TestLoopExclusiveClaim(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	model := conversationModelFunc(func(ctx context.Context, _ ConversationRequest) (ConversationTurn, error) {
		close(started)
		select {
		case <-release:
			return ConversationTurn{Answer: "done"}, nil
		case <-ctx.Done():
			return ConversationTurn{}, ctx.Err()
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	path, err := storage.DatabasePath(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	secondDB, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secondDB.Close() })
	second, err := NewLoop(context.Background(), secondDB, loop.gateway, model, loopConfig())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := loop.Run(context.Background(), id); done <- err }()
	<-started
	if _, err := second.Run(context.Background(), id); !errors.Is(err, ErrBusy) {
		t.Fatalf("second run: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestLoopDeliversDuringOperation checks the boundary after a gateway call.
func TestLoopDeliversDuringOperation(t *testing.T) {
	ctx := context.Background()
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(`{"goal":"research","profile":"test"}`)}}, nil
		}
		if len(req.Messages) != 3 || req.Messages[0].Kind != "call" ||
			req.Messages[1].Kind != "tool" || req.Messages[2].Content != "interrupt" {
			t.Fatalf("boundary delivery: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	// This trigger simulates a message arriving while the gateway writes a worker.
	_, err := db.ExecContext(ctx, `CREATE TRIGGER test_interrupt AFTER INSERT ON workers BEGIN
		INSERT INTO inbox_messages(conversation_id, content, created_at)
		SELECT id, 'interrupt', '2026-01-01T00:00:00Z' FROM conversations;
		END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after boundary: %#v, %v", pending, err)
	}
}

// TestResponseCommitRechecksInbox verifies the write boundary after an earlier check.
func TestResponseCommitRechecksInbox(t *testing.T) {
	for _, kind := range []string{"assistant", "call"} {
		for _, invalid := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_invalid_%t", kind, invalid), func(t *testing.T) {
				ctx := context.Background()
				loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
					return ConversationTurn{}, nil
				}), loopConfig())
				owner, err := loop.claim(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if count, err := loop.importInbox(ctx, id); err != nil || count != 0 {
					t.Fatalf("initial check: %d, %v", count, err)
				}
				path, err := storage.DatabasePath(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				sender, err := storage.Open(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = sender.Close() })
				for _, text := range []string{"first interruption", "second interruption"} {
					if _, err := inbox.Send(ctx, sender, inbox.Conversation(id), text); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "call" {
					_, err := loop.saveResponseWithCallIDAndBudget(ctx, id, owner, "call", "list", `{"limit":1}`,
						"bad\nid", nil, loop.config.MaxContextBytes, 0)
					if !errors.Is(err, errInterrupted) {
						t.Fatalf("invalid stale call ID took precedence over interruption: %v", err)
					}
				}
				name, content := "", "stale"
				if kind == "call" {
					name, content = "list", `{"limit":1}`
				}
				var precondition error
				if invalid {
					precondition = errors.New("stale error")
				}
				if _, err := loop.saveResponse(ctx, id, owner, kind, name, content, precondition); !errors.Is(err, errInterrupted) {
					t.Fatalf("stale response accepted: %v", err)
				}
				history, err := loop.History(ctx, id, 0, 10)
				if err != nil || len(history) != 0 {
					t.Fatalf("stale transcript: %#v, %v", history, err)
				}
				if count, err := loop.importInbox(ctx, id); err != nil || count != 2 {
					t.Fatalf("deliver interruptions: %d, %v", count, err)
				}
				history, err = loop.History(ctx, id, 0, 10)
				if err != nil || len(history) != 2 || history[0].Content != "first interruption" || history[1].Content != "second interruption" {
					t.Fatalf("interruption order: %#v, %v", history, err)
				}
				if _, err := loop.saveResponse(ctx, id, owner, kind, name, content, nil); err != nil {
					t.Fatalf("fresh response: %v", err)
				}
			})
		}
	}
}

// TestLoopDoesNotReturnAnswerAfterOwnershipLoss checks release failures.
func TestLoopDoesNotReturnAnswerAfterOwnershipLoss(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "answer"}, nil
	}), loopConfig())
	_, err := db.ExecContext(ctx, `CREATE TRIGGER test_lose_owner AFTER INSERT ON conversation_turns
		WHEN NEW.kind = 'assistant' BEGIN
		UPDATE conversation_runs SET owner = 'another owner' WHERE conversation_id = NEW.conversation_id;
		END`)
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); answer != "" || !errors.Is(err, ErrBusy) {
		t.Fatalf("lost ownership returned answer %q, error %v", answer, err)
	}
}

// TestLoopDoesNotDispatchAfterOwnershipLoss rolls back an unowned intent.
func TestLoopDoesNotDispatchAfterOwnershipLoss(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Call: &ConversationCall{Name: "spawn",
			Arguments: []byte(`{"goal":"research","profile":"test"}`)}}, nil
	}), loopConfig())
	_, err := db.ExecContext(ctx, `CREATE TRIGGER test_lose_owner AFTER INSERT ON conversation_turns
		WHEN NEW.kind = 'call' BEGIN
		UPDATE conversation_runs SET owner = 'another owner' WHERE conversation_id = NEW.conversation_id;
		END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrBusy) {
		t.Fatalf("lost ownership: %v", err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 0 {
		t.Fatalf("unowned operation dispatched: %#v, %v", workers, err)
	}
}

// TestConversationHistoryAndStatusDistinguishMissing checks fresh conversations.
func TestConversationHistoryAndStatusDistinguishMissing(t *testing.T) {
	ctx := context.Background()
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "answer"}, nil
	}), loopConfig())
	status, err := loop.Status(ctx, id)
	if err != nil || status.State != "idle" || status.Outcome != "" {
		t.Fatalf("fresh status: %#v, %v", status, err)
	}
	if history, err := loop.History(ctx, id, 0, 10); err != nil || len(history) != 0 {
		t.Fatalf("fresh history: %#v, %v", history, err)
	}
	if _, err := loop.Status(ctx, "missing"); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("missing status: %v", err)
	}
	if _, err := loop.History(ctx, "missing", 0, 10); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("missing history: %v", err)
	}
}

// TestLoopLimitsAndErrors checks limits and rejects external operations.
func TestLoopLimitsAndErrors(t *testing.T) {
	tests := []struct {
		name   string
		turn   ConversationTurn
		config func(*LoopConfig)
		want   error
	}{
		{"repeated call", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, nil, ErrLoopLimit},
		{"tool limit", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, func(c *LoopConfig) { c.MaxToolCalls = 1 }, ErrLoopLimit},
		{"model limit", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, func(c *LoopConfig) { c.MaxModelCalls = 1 }, ErrLoopLimit},
		{"external tool", ConversationTurn{Call: &ConversationCall{Name: "search_web", Arguments: []byte(`{}`)}}, nil, nil},
		{"invalid arguments", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`[]`)}}, nil, nil},
		{"unknown field", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1,"extra":1}`)}}, nil, nil},
		{"invalid turn", ConversationTurn{}, nil, nil},
		{"oversized answer", ConversationTurn{Answer: strings.Repeat("x", maxLoopOutput+1)}, nil, ErrLoopLimit},
		{"oversized arguments", ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"value":"` + strings.Repeat("x", maxLoopArgument) + `"}`)}}, nil, ErrLoopLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := loopConfig()
			if tt.config != nil {
				tt.config(&config)
			}
			loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
				return tt.turn, nil
			}), config)
			_, err := loop.Run(context.Background(), id)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("run error: %v", err)
			}
		})
	}
}

// TestLoopContextLimitKeepsInboxPending prevents acknowledging undeliverable text.
func TestLoopContextLimitKeepsInboxPending(t *testing.T) {
	config := loopConfig()
	config.MaxContextBytes = 3
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		t.Fatal("model should not be called")
		return ConversationTurn{}, nil
	}), config)
	ctx := context.Background()
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "long"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("context limit: %v", err)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending: %#v, %v", pending, err)
	}
}

// TestLoopStoresOutcomeAtContextLimit keeps the result of an already-run call.
func TestLoopStoresOutcomeAtContextLimit(t *testing.T) {
	config := loopConfig()
	// The budget fits the call, its arguments and the turn id, plus the fixed
	// instruction text the run always carries (here the no-workspace note).
	config.MaxContextBytes = len("list") + len(`{"limit":1}`) + len("falco-turn-1") + len(noWorkspaceIdentity)
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, nil
	}), config)
	ctx := context.Background()
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("context limit: %v", err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || history[0].Kind != "call" || history[1].Kind != "tool" {
		t.Fatalf("operation history: %#v, %v", history, err)
	}
	status, err := loop.Status(ctx, id)
	if err != nil || status.State != "idle" || status.Outcome != "limit_reached" {
		t.Fatalf("limited status: %#v, %v", status, err)
	}
}

// TestLoopRecoveryRequiresReview preserves an uncertain operation without replay.
func TestLoopRecoveryRequiresReview(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "continued"}, nil
	}), loopConfig())
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.saveResponseWithCallIDAndBudget(ctx, id, owner, "call", "spawn", `{"goal":"work"}`,
		"provider-pending-call", nil, loop.config.MaxContextBytes, 0); err != nil {
		t.Fatal(err)
	}
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	recovered, err := NewLoop(ctx, reopened, loop.gateway, loop.model, loop.config)
	if err != nil {
		t.Fatal(err)
	}
	if err := recovered.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	status, err := recovered.Status(ctx, id)
	if err != nil || status.State != "uncertain" || status.Outcome != "uncertain" {
		t.Fatalf("recovered status: %#v, %v", status, err)
	}
	if _, err := recovered.Run(ctx, id); !errors.Is(err, ErrBusy) {
		t.Fatalf("uncertain run: %v", err)
	}
	history, err := recovered.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || !strings.Contains(history[1].Content, "unknown") ||
		history[0].ToolCallID != "provider-pending-call" || history[1].ToolCallID != history[0].ToolCallID {
		t.Fatalf("recovery history: %#v, %v", history, err)
	}
	if err := recovered.ResolveUncertain(ctx, id, "No worker was created."); err != nil {
		t.Fatal(err)
	}
	history, err = recovered.History(ctx, id, 0, 10)
	if err != nil || len(history) != 3 || history[2].Kind != "review" {
		t.Fatalf("review history: %#v, %v", history, err)
	}
	if answer, err := recovered.Run(ctx, id); err != nil || answer != "continued" {
		t.Fatalf("resumed: %q, %v", answer, err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 0 {
		t.Fatalf("replayed worker: %#v, %v", workers, err)
	}
}

// TestRecoverLegacyPendingCallAssignsStableFallback pairs a pre-ID call with its recovered result.
func TestRecoverLegacyPendingCallAssignsStableFallback(t *testing.T) {
	ctx := context.Background()
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "unused"}, nil
	}), loopConfig())
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	callTurnID, err := loop.saveResponse(ctx, id, owner, "call", "spawn", `{"goal":"work"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	wantID := fmt.Sprintf("falco-turn-%d", callTurnID)
	if err != nil || len(history) != 2 || history[0].ToolCallID != wantID || history[1].ToolCallID != wantID {
		t.Fatalf("legacy recovery IDs: %#v, %v", history, err)
	}
}

// TestLoopMutationFailureRequiresReview avoids retrying an ambiguous mutation.
func TestLoopMutationFailureRequiresReview(t *testing.T) {
	ctx := context.Background()
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Call: &ConversationCall{Name: "stop", Arguments: []byte(`{"worker_id":"missing"}`)}}, nil
	}), loopConfig())
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrUncertain) || errors.Is(err, ErrBusy) {
		t.Fatalf("mutation failure: %v", err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrBusy) {
		t.Fatalf("uncertain run: %v", err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 2 || !strings.Contains(history[1].Content, "unknown") {
		t.Fatalf("uncertain transcript: %#v, %v", history, err)
	}
	if err := loop.ResolveUncertain(ctx, id, " "); err == nil {
		t.Fatal("empty review accepted")
	}
}

// TestLoopFailedModelRetainsInput permits retry without losing delivered text.
func TestLoopFailedModelRetainsInput(t *testing.T) {
	ctx := context.Background()
	count := 0
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		count++
		if len(req.Messages) != 1 || req.Messages[0].Content != "question" {
			t.Fatalf("model context: %#v", req.Messages)
		}
		if count == 1 {
			return ConversationTurn{}, errors.New("model unavailable")
		}
		return ConversationTurn{Answer: "answer"}, nil
	}), loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "question"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err == nil {
		t.Fatal("model failure was ignored")
	}
	status, err := loop.Status(ctx, id)
	if err != nil || status.State != "idle" || status.Outcome != "failed" {
		t.Fatalf("failed status: %#v, %v", status, err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "answer" {
		t.Fatalf("retry: %q, %v", answer, err)
	}
}

// TestRecoverBeforeOperation retains delivered input and marks interruption.
func TestRecoverBeforeOperation(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		if len(req.Messages) != 1 || req.Messages[0].Content != "question" {
			t.Fatalf("recovered context: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "answer"}, nil
	}), loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "question"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.claim(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := loop.Recover(ctx, id); err != nil {
		t.Fatal(err)
	}
	status, err := loop.Status(ctx, id)
	if err != nil || status.State != "idle" || status.Outcome != "interrupted" {
		t.Fatalf("recovered status: %#v, %v", status, err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "answer" {
		t.Fatalf("resume: %q, %v", answer, err)
	}
}

// TestLoopTimeLimit reports a cooperative model deadline.
func TestLoopTimeLimit(t *testing.T) {
	config := loopConfig()
	config.MaxSeconds = 1
	loop, _, id := loopFixture(t, conversationModelFunc(func(ctx context.Context, _ ConversationRequest) (ConversationTurn, error) {
		<-ctx.Done()
		return ConversationTurn{}, ctx.Err()
	}), config)
	start := time.Now()
	if _, err := loop.Run(context.Background(), id); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("deadline: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("deadline was not enforced")
	}
}

// TestLoopReportsModelMistakesBackToModel checks that a read-only call with an
// unknown conversation id returns an error result and the run carries on.
func TestLoopReportsModelMistakesBackToModel(t *testing.T) {
	ctx := context.Background()
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{Name: "read_chat",
				Arguments: []byte(`{"chat_id":"missing","turn_id":1}`)}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Kind != "tool" || !strings.Contains(last.Content, "chat_id") {
			t.Fatalf("model did not see the error: %#v", last)
		}
		return ConversationTurn{Answer: "recovered"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "recovered" {
		t.Fatalf("run: %q, %v", answer, err)
	}
}

// TestArgumentMistakesAreReturnedToTheModel checks that a call with a missing,
// unknown or null argument is reported back instead of ending the run.
func TestArgumentMistakesAreReturnedToTheModel(t *testing.T) {
	for _, msg := range []string{
		"missing required operation argument: query",
		"unknown operation argument: foo",
		"null operation argument",
		"operation arguments must be an object",
	} {
		if _, ok := recoverableOperationError(errors.New(msg)); !ok {
			t.Errorf("%q should be recoverable", msg)
		}
	}
}

// TestHelpAndSkillSentinelsAreRecoverable checks the sentinels behind the
// read_help and load_skill mistakes a model can make are reported back as
// plain JSON errors instead of ending the run: an unknown or non-help id
// (help.ErrNotFound), a page outside the file (help.ErrInvalidPage) and an
// unbound skill_id (errSkillNotBound). A storage fault stays fatal.
func TestHelpAndSkillSentinelsAreRecoverable(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("%w: %q; search the help files for the available ids", help.ErrNotFound, "help/nope"),
		fmt.Errorf("%w: help file %q has 10 lines; start 11 is past the end", help.ErrInvalidPage, "help/style-pdf"),
		fmt.Errorf("%w: nope", errSkillNotBound),
	} {
		feedback, ok := recoverableOperationError(err)
		if !ok {
			t.Errorf("%v should be recoverable", err)
			continue
		}
		if !strings.Contains(feedback, `"error"`) {
			t.Errorf("feedback %q is not a JSON error object", feedback)
		}
	}
	if _, ok := recoverableOperationError(errors.New("disk I/O error")); ok {
		t.Error("storage fault marked recoverable")
	}
}

// TestSearchNeedsOnlyQueryAndLimit checks that areas, mode and offset are optional.
func TestSearchNeedsOnlyQueryAndLimit(t *testing.T) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs("search", []byte(`{"query":"x","limit":3}`), &a); err != nil {
		t.Fatal(err)
	}
}

// TestLoopTellsTheWorkspaceIdentity checks the agent is told where the chat
// operates: a chat in no workspace hears the global-list note, and a chat in
// a workspace hears its name and id.
func TestLoopTellsTheWorkspaceIdentity(t *testing.T) {
	ctx := context.Background()
	var identities []string
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		identities = append(identities, req.WorkspaceIdentity)
		return ConversationTurn{Answer: "done"}, nil
	}), loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(identities) == 0 || identities[0] != noWorkspaceIdentity {
		t.Fatalf("identity without workspace: %q", identities)
	}

	// Move the chat into a workspace and run again: the note names it.
	ws, err := workspaces.New(db).Create(ctx, "Project X", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = ?`, ws.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "again"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	last := identities[len(identities)-1]
	if !strings.Contains(last, "Project X") || !strings.Contains(last, ws.ID) {
		t.Fatalf("identity with workspace: %q", last)
	}
}
