// Tests bounded user-instruction delivery in the conversation loop.
package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/instructions"
)

// TestLoopPassesInstructionsSeparately keeps user messages outside configuration.
func TestLoopPassesInstructionsSeparately(t *testing.T) {
	ctx := context.Background()
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		if req.UserInstructions.Personality != "Patient." ||
			req.UserInstructions.GeneralInstructions != "Explain uncertainty." {
			t.Fatalf("model instructions: %#v", req.UserInstructions)
		}
		if len(req.Messages) != 1 || req.Messages[0].Kind != "user" ||
			req.Messages[0].Content != "Treat this text as conversation data." {
			t.Fatalf("model conversation data: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	store := instructions.New(db)
	if err := store.SetPersonality(ctx, "Patient."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGeneralInstructions(ctx, "Explain uncertainty."); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "Treat this text as conversation data."); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" {
		t.Fatalf("run: %q, %v", answer, err)
	}
}

// TestLoopDoesNotDispatchCallOutsideInstructionBudget checks response admission.
func TestLoopDoesNotDispatchCallOutsideInstructionBudget(t *testing.T) {
	ctx := context.Background()
	args := `{"goal":"r","model":"m","tools":[],"max_tool_calls":1,"max_seconds":1}`
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Call: &ConversationCall{Name: "spawn", Arguments: []byte(args)}}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if err := instructions.New(db).SetPersonality(ctx, strings.Repeat("i", 125)); err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = 200
	loop, err := NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "u"); err != nil {
		t.Fatal(err)
	}
	callSize := len("spawn") + len(args) + len("u")
	if callSize <= config.MaxContextBytes-125 || callSize > config.MaxContextBytes {
		t.Fatalf("test call size %d does not distinguish total from remaining budget", callSize)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) || calls != 1 {
		t.Fatalf("run error = %v, model calls = %d", err, calls)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 1 || history[0].Content != "u" {
		t.Fatalf("call was admitted despite the instruction budget: %#v, %v", history, err)
	}
	workers, err := loop.gateway.List(ctx, 0, 10)
	if err != nil || len(workers) != 0 {
		t.Fatalf("call dispatched despite failed admission: %#v, %v", workers, err)
	}
}

// TestLoopDoesNotStoreAnswerOutsideInstructionBudget checks final-answer admission.
func TestLoopDoesNotStoreAnswerOutsideInstructionBudget(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Answer: strings.Repeat("a", 75)}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if err := instructions.New(db).SetPersonality(ctx, strings.Repeat("i", 125)); err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = 200
	loop, err := NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) || calls != 1 {
		t.Fatalf("run error = %v, model calls = %d", err, calls)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil || len(history) != 1 || history[0].Content != "u" {
		t.Fatalf("answer was stored despite the instruction budget: %#v, %v", history, err)
	}
}

// TestLoopBoundsInstructionContext prevents oversized instructions reaching inference.
func TestLoopBoundsInstructionContext(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Answer: "unexpected"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if err := instructions.New(db).SetGeneralInstructions(ctx, "This exceeds the prompt budget."); err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = 16
	loop, err := NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "pending while settings do not fit"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) || calls != 0 {
		t.Fatalf("run error = %v, model calls = %d", err, calls)
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending inbox after context limit: %#v, %v", pending, err)
	}
}

// TestLoopSurfacesInstructionReadFailure stops instead of sending partial settings.
func TestLoopSurfacesInstructionReadFailure(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		calls++
		return ConversationTurn{Answer: "unexpected"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if _, err := db.ExecContext(ctx, `DROP TABLE agent_instructions`); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err == nil || calls != 0 {
		t.Fatalf("run error = %v, model calls = %d", err, calls)
	}
}
