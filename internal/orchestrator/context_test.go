// Tests for pruning reloadable result text from model context.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/ctxprune"
	"falco/internal/inbox"
	"falco/internal/instructions"
	"falco/internal/results"
	"falco/internal/workers"
)

// recordOperation saves one paired gateway operation in the durable transcript.
func recordOperation(t *testing.T, loop *Loop, id, owner, name, args string) string {
	t.Helper()
	ctx := context.Background()
	callID, err := loop.saveResponse(ctx, id, owner, "call", name, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	output, _, err := loop.dispatch(ctx, name, []byte(args))
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.saveResult(ctx, id, owner, callID, name, output, false); err != nil {
		t.Fatal(err)
	}
	return output
}

// saveContextResult stores deterministic searchable text for context tests.
func saveContextResult(t *testing.T, loop *Loop, taskID, text string) results.Result {
	t.Helper()
	result, err := loop.gateway.results.Save(context.Background(), results.Input{TaskID: taskID, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// readArgs formats a stored-result page request.
func readArgs(id string) string {
	return fmt.Sprintf(`{"result_id":%q,"start":1,"count":8}`, id)
}

// historyBytes measures the transcript fields counted by the context limit.
func historyBytes(messages []ConversationMessage) int {
	var size int
	for _, m := range messages {
		size += len(m.Name) + len(m.Content) + len(m.ToolCallID)
	}
	return size
}

// TestLegacyFallbackIDsCountTowardContextWithoutRewritingHistory aligns model and codec bounds.
func TestLegacyFallbackIDsCountTowardContextWithoutRewritingHistory(t *testing.T) {
	ctx := context.Background()
	const callTurnID = 100
	fallbackID := fmt.Sprintf("falco-turn-%d", callTurnID)
	config := loopConfig()
	config.MaxContextBytes = len("list") + len("{}") + len("list") + len("result") + 2*len(fallbackID)
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		t.Fatal("context read should not invoke the model")
		return ConversationTurn{}, nil
	}), config)
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(id, conversation_id, kind, name, content, created_at)
		VALUES (?, ?, 'call', 'list', '{}', 'date'),
			(?, ?, 'tool', 'list', 'result', 'date')`, callTurnID, id, callTurnID+1, id); err != nil {
		t.Fatal(err)
	}
	messages, err := loop.contextMessages(ctx, id)
	if err != nil || len(messages) != 2 || historyBytes(messages) != config.MaxContextBytes ||
		messages[0].ToolCallID != fallbackID || messages[1].ToolCallID != fallbackID ||
		messages[0].Content != "{}" || messages[1].Content != "result" {
		t.Fatalf("legacy context and budget: %#v, %v", messages, err)
	}
	var storedIDs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_turns WHERE tool_call_id != ''`).Scan(&storedIDs); err != nil || storedIDs != 0 {
		t.Fatalf("legacy rows were rewritten: %d, %v", storedIDs, err)
	}
}

// TestContextPrunesOldestResultForInbox preserves history and reloadable pages.
func TestContextPrunesOldestResultForInbox(t *testing.T) {
	ctx := context.Background()
	var first, second results.Result
	var firstOutput, secondOutput string
	input := "Please continue."
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 2 {
			if len(req.Messages) != 7 || req.Messages[5].Kind != "call" ||
				req.Messages[6].Kind != "tool" || req.Messages[6].Content != firstOutput {
				t.Fatal("the model could not reload the stored result")
			}
			return ConversationTurn{Answer: "Continuing."}, nil
		}
		if len(req.Messages) != 5 || req.Messages[0].Kind != "call" || req.Messages[1].Kind != "tool" ||
			req.Messages[2].Kind != "call" || req.Messages[3].Kind != "tool" || req.Messages[4].Content != input {
			t.Fatalf("paired context: %#v", req.Messages)
		}
		var placeholder struct {
			Pruned     bool   `json:"pruned"`
			ResultID   string `json:"result_id"`
			Bytes      int    `json:"bytes"`
			ChunkCount int    `json:"chunk_count"`
			Start      int    `json:"start"`
			Count      int    `json:"count"`
			NextChunk  int    `json:"next_chunk"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &placeholder); err != nil ||
			!placeholder.Pruned || placeholder.ResultID != first.ID || placeholder.Bytes != first.Bytes ||
			placeholder.ChunkCount != first.ChunkCount || placeholder.Start != 1 || placeholder.Count != first.ChunkCount {
			t.Fatalf("reload placeholder: %#v, %v", placeholder, err)
		}
		if req.Messages[3].Content != secondOutput {
			t.Fatal("newer result was pruned before the older one")
		}
		return ConversationTurn{Call: &ConversationCall{Name: "read_result", Arguments: []byte(readArgs(first.ID))}}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	first = saveContextResult(t, loop, "first-task", strings.Repeat("first ", 110))
	second = saveContextResult(t, loop, "second-task", strings.Repeat("second ", 95))
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	firstOutput = recordOperation(t, loop, id, owner, "read_result", readArgs(first.ID))
	secondOutput = recordOperation(t, loop, id, owner, "read_result", readArgs(second.ID))
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = historyBytes(history) + len(input) - 100
	config.PruneTriggerPercent, config.PruneTargetPercent = 100, 95
	loop, err = NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), input); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Continuing." {
		t.Fatalf("run after pruning: %q, %v", answer, err)
	}
	history, err = loop.History(ctx, id, 0, 100)
	if err != nil || len(history) != 8 || history[1].Content != firstOutput ||
		history[3].Content != secondOutput || history[6].Content != firstOutput {
		t.Fatalf("durable history changed: %d turns, %v", len(history), err)
	}
	page, err := loop.gateway.ReadResult(ctx, first.ID, 1, 8)
	if err != nil || len(page.Chunks) != first.ChunkCount {
		t.Fatalf("reload: %#v, %v", page, err)
	}
	var reconstructed strings.Builder
	for _, chunk := range page.Chunks {
		reconstructed.WriteString(chunk.Text)
	}
	if reconstructed.String() != strings.Repeat("first ", 110) {
		t.Fatal("reloaded content differs")
	}
	pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending inbox: %#v, %v", pending, err)
	}
}

// TestContextProtectsLatestResultUntilUserTurn keeps fresh output visible.
func TestContextProtectsLatestResultUntilUserTurn(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if len(req.Messages) != 3 || !strings.Contains(req.Messages[1].Content, `"pruned":true`) ||
			req.Messages[2].Content != "continue" {
			t.Fatalf("context after interruption: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "Done."}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	result := saveContextResult(t, loop, "task", strings.Repeat("text ", 140))
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	output := recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = len(output) - 100
	loop, err = NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) || calls != 0 {
		t.Fatalf("latest result should remain intact: %v, calls %d", err, calls)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "continue"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." || calls != 1 {
		t.Fatalf("run with interruption: %q, %v, calls %d", answer, err, calls)
	}
}

// TestContextDoesNotPruneMissingOrAlteredChunks leaves undeliverable input queued.
func TestContextDoesNotPruneMissingOrAlteredChunks(t *testing.T) {
	for _, mutation := range []string{"delete", "change"} {
		t.Run(mutation, func(t *testing.T) {
			ctx := context.Background()
			loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
				t.Fatal("model should not see an unreloadable placeholder")
				return ConversationTurn{}, nil
			}), loopConfig())
			result := saveContextResult(t, loop, "task", strings.Repeat("evidence ", 75))
			owner, err := loop.claim(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			output := recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
			if err := loop.release(ctx, id, owner, "completed", false); err != nil {
				t.Fatal(err)
			}
			if mutation == "delete" {
				_, err = db.ExecContext(ctx, `DELETE FROM content_chunks WHERE number = 1 AND item_id IN (SELECT id FROM content_items WHERE kind = 'result' AND ref = ?)`, result.ID)
			} else {
				_, err = db.ExecContext(ctx, `UPDATE content_chunks SET text = 'changed' WHERE number = 1 AND item_id IN (SELECT id FROM content_items WHERE kind = 'result' AND ref = ?)`, result.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			config := loopConfig()
			config.MaxContextBytes = len(output) - 100
			loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "continue"); err != nil {
				t.Fatal(err)
			}
			if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
				t.Fatalf("unreloadable result: %v", err)
			}
			pending, err := inbox.Pending(ctx, db, inbox.Conversation(id), 0, 10)
			if err != nil || len(pending) != 1 {
				t.Fatalf("message was lost: %#v, %v", pending, err)
			}
		})
	}
}

// TestContextProtectsLatestUserTurn keeps every recent call and result intact.
func TestContextProtectsLatestUserTurn(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		t.Fatal("model must not be called when protected turns exceed the limit")
		return ConversationTurn{}, nil
	}), loopConfig())
	result := saveContextResult(t, loop, "task", strings.Repeat("evidence ", 100))
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	oldOutput := recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "latest question"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
	}
	if _, err := loop.saveResponse(ctx, id, owner, "assistant", "", "latest answer", nil); err != nil {
		t.Fatal(err)
	}
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 100)
	if err != nil || len(history) != 8 {
		t.Fatalf("history: %d turns, %v", len(history), err)
	}
	placeholder, ok := resultPlaceholder("read_result", readArgs(result.ID), oldOutput)
	if !ok {
		t.Fatal("old result must be reloadable")
	}
	config := loopConfig()
	config.MaxContextBytes = historyBytes(history) - (len(oldOutput) - len(placeholder))
	config.PruneTriggerPercent, config.PruneTargetPercent = 100, 60
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := loop.contextMessages(ctx, id)
	if err != nil || len(messages) != len(history) {
		t.Fatalf("pruned context: %d turns, %v", len(messages), err)
	}
	if messages[1].Content != placeholder {
		t.Fatal("eligible older result was not pruned")
	}
	for i := 2; i < len(history); i++ {
		if messages[i] != history[i] {
			t.Fatalf("latest user turn changed at message %d", i)
		}
	}
	config.MaxContextBytes--
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
		t.Fatalf("protected context limit: %v", err)
	}
	status, err := loop.Status(ctx, id)
	if err != nil || status.State != "idle" || status.Outcome != "limit_reached" {
		t.Fatalf("limited status: %#v, %v", status, err)
	}
	unchanged, err := loop.History(ctx, id, 0, 100)
	if err != nil || len(unchanged) != len(history) {
		t.Fatalf("durable history: %d turns, %v", len(unchanged), err)
	}
	for i := range history {
		if unchanged[i] != history[i] {
			t.Fatalf("durable history changed at message %d", i)
		}
	}
}

// TestContextTriggerBoundary leaves results intact at the configured threshold.
func TestContextTriggerBoundary(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	result := saveContextResult(t, loop, "task", strings.Repeat("text ", 140))
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	output := recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "next"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = historyBytes(history)
	config.PruneTriggerPercent, config.PruneTargetPercent = 100, 60
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	contextAtLimit, err := loop.contextMessages(ctx, id)
	if err != nil || contextAtLimit[1].Content != output {
		t.Fatalf("result changed at threshold: %v", err)
	}
	config.MaxContextBytes--
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	contextAboveLimit, err := loop.contextMessages(ctx, id)
	if err != nil || !strings.Contains(contextAboveLimit[1].Content, `"pruned":true`) {
		t.Fatalf("result not pruned above threshold: %v", err)
	}
}

// TestContextTriggerCountsInstructions uses the full assembled context threshold.
func TestContextTriggerCountsInstructions(t *testing.T) {
	ctx := context.Background()
	const instructionBytes = 200
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		if len(req.UserInstructions.GeneralInstructions) != instructionBytes {
			t.Fatalf("model instructions: %d bytes", len(req.UserInstructions.GeneralInstructions))
		}
		if len(req.Messages) < 3 || !strings.Contains(req.Messages[1].Content, `"pruned":true`) {
			t.Fatalf("total context did not trigger pruning: %#v", req.Messages)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	if err := instructions.New(db).SetGeneralInstructions(ctx, strings.Repeat("i", instructionBytes)); err != nil {
		t.Fatal(err)
	}
	result := saveContextResult(t, loop, "task", strings.Repeat("x", 400))
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	recordOperation(t, loop, id, owner, "read_result", readArgs(result.ID))
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "latest"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	totalBytes := historyBytes(history)
	config := loopConfig()
	config.MaxContextBytes = (totalBytes*100+79)/80 + instructionBytes
	config.PruneTriggerPercent, config.PruneTargetPercent = 80, 60
	loop, err = NewLoop(ctx, db, loop.gateway, model, config)
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" {
		t.Fatalf("run with instruction-aware pruning: %q, %v", answer, err)
	}
}

// TestContextTargetIsBestEffort keeps valid messages when there is nothing to prune.
func TestContextTargetIsBestEffort(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	config := loopConfig()
	config.MaxContextBytes = 5
	loop, err := NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
		t.Fatal(err)
	}
	if count, err := loop.importInbox(ctx, id); err != nil || count != 1 {
		t.Fatalf("delivery at hard limit: %d, %v", count, err)
	}
	messages, err := loop.contextMessages(ctx, id)
	if err != nil || len(messages) != 1 || messages[0].Content != "hello" {
		t.Fatalf("context at hard limit: %#v, %v", messages, err)
	}
}

// TestContextPlaceholderKeepsPartialResultFlags preserves paging and status.
func TestContextPlaceholderKeepsPartialResultFlags(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	path, err := loop.gateway.results.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := results.Open(ctx, path, results.Limits{ChunkBytes: 1024, MaxBytes: 1500})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	result, err := store.Save(ctx, results.Input{TaskID: "task", Text: strings.Repeat("x", 3000)})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	output := recordOperation(t, loop, id, owner, "read_result",
		fmt.Sprintf(`{"result_id":%q,"start":1,"count":1}`, result.ID))
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "next"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = len(output) - 100
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := loop.contextMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var placeholder struct {
		Pruned     bool `json:"pruned"`
		Incomplete bool `json:"incomplete"`
		Truncated  bool `json:"truncated"`
		Start      int  `json:"start"`
		Count      int  `json:"count"`
		NextChunk  int  `json:"next_chunk"`
	}
	if err := json.Unmarshal([]byte(messages[1].Content), &placeholder); err != nil ||
		!placeholder.Pruned || !placeholder.Incomplete || !placeholder.Truncated ||
		placeholder.Start != 1 || placeholder.Count != 1 || placeholder.NextChunk != 2 {
		t.Fatalf("partial-result placeholder: %#v, %v", placeholder, err)
	}
}

// TestContextPrunesInlineAndSearchExcerpts keeps their metadata and reload hints.
func TestContextPrunesInlineAndSearchExcerpts(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	path, err := loop.gateway.results.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	largeChunks, err := results.Open(ctx, path, results.Limits{ChunkBytes: 1024, MaxBytes: 2048})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = largeChunks.Close() })
	worker, err := loop.gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.gateway.workers.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := largeChunks.Save(ctx, results.Input{TaskID: worker.ID, Text: "needle " + strings.Repeat("x", 700)})
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.gateway.workers.Finish(ctx, worker.ID, workers.Completed, "", "done", result.ID); err != nil {
		t.Fatal(err)
	}
	owner, err := loop.claim(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	inspect := recordOperation(t, loop, id, owner, "inspect", fmt.Sprintf(`{"worker_id":%q}`, worker.ID))
	// Older conversations hold calls of the retired search_results tool; their
	// stored output must still be pruned, so it is recorded by hand here.
	searchArgs := `{"query":"needle","limit":1}`
	searchCall, err := loop.saveResponse(ctx, id, owner, "call", "search_results", searchArgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyPage, err := loop.gateway.SearchResultsMode(ctx, "needle", 0, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	searchJSON, _ := json.Marshal(legacyPage)
	search := string(searchJSON)
	if err := loop.saveResult(ctx, id, owner, searchCall, "search_results", search, false); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.saveResponse(ctx, id, owner, "assistant", "", "old answer", nil); err != nil {
		t.Fatal(err)
	}
	if err := loop.release(ctx, id, owner, "completed", false); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	config := loopConfig()
	config.MaxContextBytes = historyBytes(history) - 500
	config.PruneTriggerPercent, config.PruneTargetPercent = 100, 50
	loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := loop.contextMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var view WorkerView
	if err := json.Unmarshal([]byte(messages[1].Content), &view); err != nil || view.Result == nil ||
		view.Result.Inline != nil || view.Result.Info.ID != result.ID || !strings.Contains(view.Result.RetrievalHint, "read_result") {
		t.Fatalf("inspect placeholder: %#v, %v", view.Result, err)
	}
	var page SearchPage
	if err := json.Unmarshal([]byte(messages[3].Content), &page); err != nil || len(page.Hits) != 1 ||
		page.Hits[0].ResultID != result.ID || page.Hits[0].ChunkNumber != 1 || !strings.Contains(page.Hits[0].Excerpt, "read_result") {
		t.Fatalf("search placeholder: %#v, %v", page, err)
	}
	history, err = loop.History(ctx, id, 0, 10)
	if err != nil || history[1].Content != inspect || history[3].Content != search {
		t.Fatal("original tool outputs were changed")
	}
}

// TestContextRejectsUnpairedAndMalformedOutputs never invents reloadable content.
func TestContextRejectsUnpairedAndMalformedOutputs(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		paired  bool
		content string
	}{
		{false, strings.Repeat("invalid", 100)},
		{true, strings.Repeat("invalid", 100)},
		{true, `{"error":"` + strings.Repeat("x", 700) + `"}`},
	} {
		loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
			t.Fatal("model should not see malformed output")
			return ConversationTurn{}, nil
		}), loopConfig())
		if test.paired {
			_, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
				VALUES (?, 'call', 'read_result', '{"result_id":"missing","start":1,"count":1}', '')`, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
			VALUES (?, 'tool', 'read_result', ?, '')`, id, test.content)
		if err != nil {
			t.Fatal(err)
		}
		config := loopConfig()
		config.MaxContextBytes = len(test.content) - 1
		loop, err = NewLoop(ctx, db, loop.gateway, loop.model, config)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "next"); err != nil {
			t.Fatal(err)
		}
		if _, err := loop.Run(ctx, id); !errors.Is(err, ErrLoopLimit) {
			t.Fatalf("unpaired output: %v", err)
		}
	}
}

// TestPruneThresholdBounds validates threshold defaults and explicit limits.
func TestPruneThresholdBounds(t *testing.T) {
	loop, db, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	if loop.config.PruneTriggerPercent != 80 || loop.config.PruneTargetPercent != 60 {
		t.Fatalf("default thresholds: %#v", loop.config)
	}
	for _, pair := range [][2]int{{0, 10}, {80, 80}, {101, 60}, {80, 0}} {
		config := loopConfig()
		config.PruneTriggerPercent, config.PruneTargetPercent = pair[0], pair[1]
		if _, err := NewLoop(context.Background(), db, loop.gateway, loop.model, config); err == nil {
			t.Fatalf("invalid thresholds accepted: %v", pair)
		}
	}
}

// summaryStub is a fixed summarizer for shared-pruning tests.
type summaryStub struct{}

// Summarize returns a short fixed text.
func (summaryStub) Summarize(context.Context, []ctxprune.Message) (string, error) {
	return "earlier work summarized", nil
}

// TestSharedPruneSkillArgumentsAndSummary checks the shared steps on conversation messages.
func TestSharedPruneSkillArgumentsAndSummary(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.ContextWindowTokens = 1000
	loop, db, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), config)
	store, err := ctxprune.NewSQLStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("s", 2400)
	messages := []ConversationMessage{
		{ID: 1, Kind: "user", Content: "first"},
		{ID: 2, Kind: "call", Name: "load_skill", Content: `{"skill_id":"files"}`, ToolCallID: "c1"},
		{ID: 3, Kind: "tool", Name: "load_skill", Content: big, ToolCallID: "c1"},
		{ID: 4, Kind: "call", Name: "list", Content: `{"filler":"` + big + `"}`, ToolCallID: "c2"},
		{ID: 5, Kind: "tool", Name: "list", Content: "ok", ToolCallID: "c2"},
		{ID: 6, Kind: "assistant", Content: "answer"},
		{ID: 7, Kind: "assistant", Content: "more"},
		{ID: 8, Kind: "assistant", Content: "more"},
		{ID: 9, Kind: "user", Content: "latest"},
	}
	got, err := loop.sharedPrune(ctx, "c", messages, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(messages) || !strings.Contains(got[2].Content, `skill_id "files"`) ||
		strings.Contains(got[3].Content, big) || got[1].Content != messages[1].Content {
		t.Fatalf("unexpected pruning: %+v", got)
	}
	if messages[2].Content != big {
		t.Fatal("input was modified")
	}
	// A tiny window forces the stored summary. The window must also fit the
	// summary message itself, whose untrusted-data marker takes about 60 tokens.
	loop.config.ContextWindowTokens = 200
	loop.summarizer, loop.summaries = summaryStub{}, store
	got, err = loop.sharedPrune(ctx, "c", messages, 0)
	if err != nil || got[0].Kind != "review" || !strings.Contains(got[0].Content, "turn:4") ||
		got[len(got)-1].Content != "latest" {
		t.Fatalf("summary not applied: %+v %v", got, err)
	}
}

// TestLongToolRunSummarizesInsteadOfFailing runs many tool calls, far more than
// fit the context budget. Old turns must be summarized (not rejected with a
// "cannot be reclaimed" error), the run must finish, and every request must fit.
func TestLongToolRunSummarizesInsteadOfFailing(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxModelCalls, config.MaxToolCalls, config.MaxMessages, config.MaxSeconds = 400, 400, 1000, 120
	config.MaxContextBytes = 16 << 10
	var calls int
	var largest int
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		if size := historyBytes(req.Messages); size > largest {
			largest = size
		}
		calls++
		if calls > 300 {
			return ConversationTurn{Answer: "done"}, nil
		}
		return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(fmt.Sprintf(`{"limit":1,"offset":%d}`, calls))}}, nil
	}), config)
	store, err := ctxprune.NewSQLStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	loop.summarizer, loop.summaries = summaryStub{}, store
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "start"); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "done" {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if largest > config.MaxContextBytes {
		t.Fatalf("request of %d bytes exceeds the %d byte budget", largest, config.MaxContextBytes)
	}
}

// TestLongConversationKeepsRunningPastMessageLimit stores far more turns than
// the message limit and checks that the model still gets a bounded view that
// starts with the horizon note and never splits a call from its result, while
// every stored turn stays in the database.
func TestLongConversationKeepsRunningPastMessageLimit(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxMessages = 20
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), config)
	for i := 0; i < 100; i++ {
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
			VALUES (?, 'call', 'list', '{}', 'date'), (?, 'tool', 'list', 'result', 'date')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	for extra := 0; extra < 6; extra++ {
		messages, err := loop.contextMessages(ctx, id)
		if err != nil {
			t.Fatalf("a long conversation must stay usable: %v", err)
		}
		if len(messages) > config.MaxMessages || messages[0].Kind != "review" || messages[0].Content != horizonNote {
			t.Fatalf("expected a bounded view starting with the note: %d messages, first %+v", len(messages), messages[0])
		}
		if messages[1].Kind != "call" || messages[len(messages)-1].Kind != "tool" {
			t.Fatalf("a call must not be split from its result: %+v", messages[1])
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO conversation_turns(conversation_id, kind, name, content, created_at)
			VALUES (?, 'call', 'list', '{}', 'date'), (?, 'tool', 'list', 'result', 'date')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	var stored int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_turns WHERE conversation_id = ?`, id).Scan(&stored); err != nil || stored != 212 {
		t.Fatalf("pruning must not delete stored turns: %d, %v", stored, err)
	}
}

// TestNarrationBesideCallIsKept stores the text a model writes before a call,
// in order, so it can be shown and is sent back to the model.
func TestNarrationBesideCallIsKept(t *testing.T) {
	ctx := context.Background()
	var calls int
	var seen []ConversationMessage
	loop, db, id := loopFixture(t, conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		seen = req.Messages
		if calls == 1 {
			return ConversationTurn{Narration: "Checking the workers.",
				Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, nil
		}
		return ConversationTurn{Answer: "done"}, nil
	}), loopConfig())
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "go"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "done" {
		t.Fatalf("run: %q, %v", answer, err)
	}
	history, err := loop.History(ctx, id, 0, 10)
	kinds := ""
	for _, m := range history {
		kinds += m.Kind + ","
	}
	if err != nil || kinds != "user,assistant,call,tool,assistant," || history[1].Content != "Checking the workers." {
		t.Fatalf("history: %s %v", kinds, err)
	}
	if len(seen) != 4 || seen[1].Kind != "assistant" {
		t.Fatalf("model did not see the narration: %#v", seen)
	}
}
