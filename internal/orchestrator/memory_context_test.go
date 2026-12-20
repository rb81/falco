// Tests that memory suggestions and their protocol label stay inside the
// orchestrator's configured context budget without making small contexts fail.
package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/memory"
)

// memoryBudgetFixture enables escape-heavy memories for one bounded model loop.
func memoryBudgetFixture(t *testing.T, budget int, model ConversationModel) (*Loop, *memory.Service, string) {
	t.Helper()
	config := loopConfig()
	config.MaxContextBytes = budget
	loop, db, id := loopFixture(t, model, config)
	service := memory.New(db, nil)
	if err := service.SetSettings(context.Background(), memory.Settings{Enabled: true, Suggestions: 5}); err != nil {
		t.Fatal(err)
	}
	loop.memory = service
	for i := 0; i < 5; i++ {
		title := strings.Repeat(`"\`, 40) + fmt.Sprint(i)
		recall := strings.Repeat(`"`, 300)
		if _, err := service.Add(context.Background(), memory.Input{
			Title: title, Description: "calendar project budget details", RecallWhen: recall,
		}, memory.Owner, memory.Active); err != nil {
			t.Fatal(err)
		}
	}
	return loop, service, id
}

// assertMemoryRequestFits checks all context text and the suggestions message
// name against the exact byte budget given to the model.
func assertMemoryRequestFits(t *testing.T, req ConversationRequest, budget int) {
	t.Helper()
	size := historyBytes(req.Messages) + len(req.UserInstructions.Personality) +
		len(req.UserInstructions.GeneralInstructions) + len(req.WorkspaceInstructions) +
		len(req.WorkspaceLibraryContext) + len(req.VoiceInstructions) + len(req.AutopilotInstructions) +
		len(req.MemorySuggestions)
	if req.WorkspaceLibraryContext != "" {
		size += len(workspaceLibraryContextName)
	}
	if req.MemorySuggestions != "" {
		size += len(MemorySuggestionsLabel)
	}
	if size > budget {
		t.Fatalf("accounted request uses %d bytes, over the %d byte budget", size, budget)
	}
}

// TestMemorySuggestionsStayWithinSmallAndNormalBudgets checks the normal,
// below-reservation, and tiny-context paths with quoted text that expands when
// encoded. Suggestions may be omitted, but an otherwise fitting chat continues.
func TestMemorySuggestionsStayWithinSmallAndNormalBudgets(t *testing.T) {
	for _, tc := range []struct {
		name        string
		budget      int
		wantSuggest bool
	}{
		{name: "normal", budget: 32 << 10, wantSuggest: true},
		{name: "below 28.5 KiB", budget: 28_000, wantSuggest: true},
		{name: "smaller context", budget: 16 << 10, wantSuggest: true},
		{name: "tiny context", budget: 1024},
		{name: "very tiny context", budget: 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
				calls++
				assertMemoryRequestFits(t, req, tc.budget)
				if len(req.MemorySuggestions) > memoryNoteLimit {
					t.Fatalf("suggestion note is %d bytes, over %d", len(req.MemorySuggestions), memoryNoteLimit)
				}
				if tc.wantSuggest && req.MemorySuggestions == "" {
					t.Fatal("expected a relevant, budgeted suggestion note")
				}
				if !tc.wantSuggest && req.MemorySuggestions != "" {
					t.Fatalf("tiny context should omit suggestions: %q", req.MemorySuggestions)
				}
				return ConversationTurn{Answer: "done"}, nil
			})
			loop, _, id := memoryBudgetFixture(t, tc.budget, model)
			if _, err := inbox.Send(context.Background(), loop.db, inbox.Conversation(id), "plan the calendar project budget today"); err != nil {
				t.Fatal(err)
			}
			if answer, err := loop.Run(context.Background(), id); err != nil || answer != "done" {
				t.Fatalf("run: %q, %v", answer, err)
			}
			if calls != 1 {
				t.Fatalf("model calls = %d, want 1", calls)
			}
		})
	}
}

// TestMemorySuggestionsYieldToNearLimitHistory ensures an optional suggestion
// reserve cannot block a message that fits when the reserve is removed.
func TestMemorySuggestionsYieldToNearLimitHistory(t *testing.T) {
	const budget = 16 << 10
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		assertMemoryRequestFits(t, req, budget)
		if req.MemorySuggestions != "" {
			t.Fatalf("suggestions should yield to the near-limit transcript: %d bytes", len(req.MemorySuggestions))
		}
		return ConversationTurn{Answer: "continued"}, nil
	})
	loop, _, id := memoryBudgetFixture(t, budget, model)
	message := "plan the calendar project budget today " + strings.Repeat("x", 14_500)
	if _, err := inbox.Send(context.Background(), loop.db, inbox.Conversation(id), message); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(context.Background(), id); err != nil || answer != "continued" {
		t.Fatalf("run with optional suggestions omitted: %q, %v", answer, err)
	}
	if calls != 1 {
		t.Fatalf("model calls = %d, want 1", calls)
	}
}

// TestMemorySuggestionsAreClearedWhenDisabledMidRun prevents a cached note from
// leaking into later requests after the owner turns suggestions off.
func TestMemorySuggestionsAreClearedWhenDisabledMidRun(t *testing.T) {
	const budget = 32 << 10
	var service *memory.Service
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		assertMemoryRequestFits(t, req, budget)
		switch calls {
		case 1:
			if req.MemorySuggestions == "" {
				t.Fatal("expected the first request to include suggestions")
			}
			if err := service.SetSettings(context.Background(), memory.Settings{Enabled: false, Suggestions: 5}); err != nil {
				t.Fatal(err)
			}
			return ConversationTurn{Call: &ConversationCall{
				Name: "memory", Arguments: []byte(`{"action":"list"}`),
			}}, nil
		case 2:
			if req.MemorySuggestions != "" {
				t.Fatalf("disabled suggestions were reused: %q", req.MemorySuggestions)
			}
			return ConversationTurn{Answer: "done"}, nil
		default:
			t.Fatalf("unexpected model call %d", calls)
			return ConversationTurn{}, nil
		}
	})
	loop, store, id := memoryBudgetFixture(t, budget, model)
	service = store
	if _, err := inbox.Send(context.Background(), loop.db, inbox.Conversation(id), "plan the calendar project budget today"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(context.Background(), id); err != nil || answer != "done" {
		t.Fatalf("run after suggestions are turned off: %q, %v", answer, err)
	}
	if calls != 2 {
		t.Fatalf("model calls = %d, want 2", calls)
	}
}
