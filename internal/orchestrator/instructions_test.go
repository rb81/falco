// Tests bounded user-instruction delivery in the conversation loop.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/instructions"
	"falco/internal/workspaces"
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
	args := `{"goal":"` + strings.Repeat("r", 40) + `","profile":"m","tools":[]}`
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

// TestLoopPassesWorkspaceInstructionsOnlyToMembers sends a workspace's
// instructions with the request of a conversation in that workspace and with
// no other conversation's request.
func TestLoopPassesWorkspaceInstructionsOnlyToMembers(t *testing.T) {
	ctx := context.Background()
	var seen []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		seen = append(seen, req.WorkspaceInstructions)
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, member := loopFixture(t, model, loopConfig())
	other, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	store := workspaces.New(db)
	w, err := store.Create(ctx, "Work", "Reply formally.")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversation(ctx, member, w.ID); err != nil {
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
	if len(seen) != 2 || seen[0] != "Reply formally." || seen[1] != "" {
		t.Fatalf("workspace instructions per conversation: %q", seen)
	}
}

// TestWorkspaceInstructionsCountAgainstBudget treats workspace text like the
// other instruction text: it shrinks the room left for messages, and text that
// leaves none fails the run.
func TestWorkspaceInstructionsCountAgainstBudget(t *testing.T) {
	ctx := context.Background()
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		t.Fatal("model must not be called when instructions fill the context")
		return ConversationTurn{}, nil
	})
	config := loopConfig()
	config.MaxContextBytes = 200
	loop, db, id := loopFixture(t, model, config)
	loop, err := NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	store := workspaces.New(db)
	w, _ := store.Create(ctx, "Big", strings.Repeat("w", 150))
	if err := store.SetConversation(ctx, id, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := instructions.New(db).SetPersonality(ctx, strings.Repeat("p", 50)); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("personality plus workspace text must use the whole budget: %v", err)
	}
}

// TestLoopAddsVoiceInstructionsOnlyWhileActive sends the fixed voice text with
// the request of a conversation in voice mode and not with any other, counts
// it against the budget, and keeps it out of the worker request type.
func TestLoopAddsVoiceInstructionsOnlyWhileActive(t *testing.T) {
	ctx := context.Background()
	var seen []string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		seen = append(seen, req.VoiceInstructions)
		return ConversationTurn{Answer: "done"}, nil
	})
	base, db, voiceID := loopFixture(t, model, loopConfig())
	loop, err := NewLoop(ctx, db, base.gateway, model, loopConfig(),
		WithVoiceMode(func(id string) bool { return id == voiceID }, "VOICE TEXT"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{voiceID, other} {
		if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
			t.Fatal(err)
		}
		if _, err := loop.Run(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || seen[0] != "VOICE TEXT" || seen[1] != "" {
		t.Fatalf("voice instructions per conversation: %q", seen)
	}

	config := loopConfig()
	config.MaxContextBytes = 100
	tight, err := NewLoop(ctx, db, base.gateway, model, config,
		WithVoiceMode(func(string) bool { return true }, strings.Repeat("v", 150)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(voiceID), "again"); err != nil {
		t.Fatal(err)
	}
	if _, err := tight.Run(ctx, voiceID); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("voice text must count against the budget: %v", err)
	}
}

// TestLoopLimitKindsAndAutopilotText checks that a run which used its budget is
// told apart from a repeated call, and that the autopilot text is sent only
// while autopilot is on.
func TestLoopLimitKindsAndAutopilotText(t *testing.T) {
	ctx := context.Background()
	var texts []string
	repeat := false
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		texts = append(texts, req.AutopilotInstructions)
		offset := len(texts)
		if repeat {
			offset = 0
		}
		return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(fmt.Sprintf(`{"limit":1,"offset":%d}`, offset))}}, nil
	})
	config := loopConfig()
	config.MaxToolCalls, config.MaxModelCalls, config.LoopThreshold = 2, 10, 3
	base, db, id := loopFixture(t, model, config)
	on := true
	loop, err := NewLoop(ctx, db, base.gateway, model, config, WithAutopilot(func(string) bool { return on }, "AUTO"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "go"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrRunSpent) || !errors.Is(err, ErrLoopLimit) || errors.Is(err, ErrRepeated) {
		t.Fatalf("a spent run must match ErrRunSpent: %v", err)
	}
	if texts[0] != "AUTO" {
		t.Fatalf("autopilot text missing: %q", texts)
	}
	repeat, on, texts = true, false, nil
	config.MaxToolCalls = 50
	again, err := NewLoop(ctx, db, base.gateway, model, config, WithAutopilot(func(string) bool { return on }, "AUTO"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "again"); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Run(ctx, id); !errors.Is(err, ErrRepeated) || errors.Is(err, ErrRunSpent) {
		t.Fatalf("a repeated call must match ErrRepeated only: %v", err)
	}
	if texts[0] != "" {
		t.Fatalf("autopilot text must not be sent while off: %q", texts)
	}
}
