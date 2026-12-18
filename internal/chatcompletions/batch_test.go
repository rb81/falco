// These tests cover bounded, fully validated model tool-call batches.
package chatcompletions

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"falco/internal/orchestrator"
)

// batchResponse builds a provider response without relying on string escaping.
func batchResponse(t *testing.T, calls []chatToolCall) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"choices": []any{map[string]any{
		"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
			"role": "assistant", "content": "Checking.", "tool_calls": calls,
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// batchCall makes one valid provider call for codec tests.
func batchCall(id, name, args string) chatToolCall {
	return chatToolCall{ID: id, Type: "function", Function: chatFunctionCall{Name: name, Arguments: args}}
}

// TestDecodeCallBatches keeps every call, its ID and its original order.
func TestDecodeCallBatches(t *testing.T) {
	raw := batchResponse(t, []chatToolCall{
		batchCall("first", "list", `{"limit":1}`),
		batchCall("second", "list", `{"limit":2}`),
	})
	turn, err := DecodeConversationResponse(raw, orchestrator.ConversationRequest{
		Tools: []orchestrator.ToolDescriptor{{Name: "list"}},
	})
	if err != nil || turn.Call != nil || len(turn.Calls) != 2 || turn.Narration != "Checking." {
		t.Fatalf("conversation batch: %+v %v", turn, err)
	}
	for i, call := range turn.Calls {
		if call.ToolCallID != []string{"first", "second"}[i] || call.Name != "list" ||
			string(call.Arguments) != fmt.Sprintf(`{"limit":%d}`, i+1) {
			t.Fatalf("conversation call %d: %+v", i, call)
		}
	}
	worker, err := DecodeWorkerResponse(raw, []string{"list"})
	if err != nil || worker.Call != nil || len(worker.Calls) != 2 || worker.Partial != "Checking." {
		t.Fatalf("worker batch: %+v %v", worker, err)
	}
	for i, call := range worker.Calls {
		if call.ToolCallID != turn.Calls[i].ToolCallID || string(call.Arguments) != string(turn.Calls[i].Arguments) {
			t.Fatalf("worker call %d: %+v", i, call)
		}
	}
}

// TestDecodeBatchRejectsInvalidLaterCalls checks nothing usable escapes a
// malformed batch, including duplicate IDs and excessive call counts.
func TestDecodeBatchRejectsInvalidLaterCalls(t *testing.T) {
	for _, test := range []struct {
		name string
		call chatToolCall
		want error
	}{
		{"duplicate ID", batchCall("first", "list", `{}`), ErrMalformedResponse},
		{"unknown tool", batchCall("second", "unknown", `{}`), ErrUnsupportedResponse},
		{"invalid arguments", batchCall("second", "list", `[]`), ErrMalformedResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := batchResponse(t, []chatToolCall{batchCall("first", "list", `{}`), test.call})
			conversation, err := DecodeConversationResponse(raw, orchestrator.ConversationRequest{
				Tools: []orchestrator.ToolDescriptor{{Name: "list"}},
			})
			if !errors.Is(err, test.want) || conversation.Call != nil || len(conversation.Calls) != 0 {
				t.Fatalf("conversation: %+v %v", conversation, err)
			}
			worker, err := DecodeWorkerResponse(raw, []string{"list"})
			if !errors.Is(err, test.want) || worker.Call != nil || len(worker.Calls) != 0 {
				t.Fatalf("worker: %+v %v", worker, err)
			}
		})
	}
	var calls []chatToolCall
	for i := 0; i < 17; i++ {
		calls = append(calls, batchCall(fmt.Sprint(i), "list", `{}`))
	}
	for _, size := range []int{0, 16, 17} {
		raw := batchResponse(t, calls[:size])
		_, err := DecodeWorkerResponse(raw, []string{"list"})
		if (err != nil) != (size != 16) {
			t.Fatalf("worker count %d: %v", size, err)
		}
		_, err = DecodeConversationResponse(raw, orchestrator.ConversationRequest{
			Tools: []orchestrator.ToolDescriptor{{Name: "list"}},
		})
		if (err != nil) != (size != 16) {
			t.Fatalf("conversation count %d: %v", size, err)
		}
	}
}

// TestDecodeWorkerBatchFinish permits completion only after all requested tools.
func TestDecodeWorkerBatchFinish(t *testing.T) {
	call := batchCall("read", "list", `{}`)
	finish := batchCall("done", finishTool, `{"output":"result","summary":"done"}`)
	turn, err := DecodeWorkerResponse(batchResponse(t, []chatToolCall{call, finish}), []string{"list"})
	if err != nil || len(turn.Calls) != 1 || turn.Complete == nil || turn.Complete.Output != "result" {
		t.Fatalf("finish after tool: %+v %v", turn, err)
	}
	turn, err = DecodeWorkerResponse(batchResponse(t, []chatToolCall{finish, call}), []string{"list"})
	if !errors.Is(err, ErrMalformedResponse) || len(turn.Calls) != 0 || turn.Complete != nil {
		t.Fatalf("finish before tool: %+v %v", turn, err)
	}
}
