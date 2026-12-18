// These tests cover providers returning batches despite the sequential-call hint.
package inference

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"falco/internal/runner"
	"falco/internal/workers"
)

// TestModelsAcceptProviderBatches checks the full provider-to-codec path for
// both roles, including the request hint and unchanged provider call IDs.
func TestModelsAcceptProviderBatches(t *testing.T) {
	reply := `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant",
	"tool_calls":[{"id":"first","type":"function","function":{"name":"list","arguments":"{}"}},
	{"id":"second","type":"function","function":{"name":"list","arguments":"{}"}}]}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Parallel *bool `json:"parallel_tool_calls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Parallel == nil || *request.Parallel {
			t.Error("parallel tool execution should still be disabled")
		}
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, false)
	conversation, err := NewConversationModel(c, ModelConfig{Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := conversation.Next(context.Background(), conversationRequest())
	if err != nil || len(turn.Calls) != 2 || turn.Calls[0].ToolCallID != "first" || turn.Calls[1].ToolCallID != "second" {
		t.Fatalf("conversation: %+v %v", turn, err)
	}
	worker, err := NewWorkerModel(c, ModelConfig{Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := worker.Next(context.Background(), runner.Request{Definition: workers.Definition{
		Goal: "find", Tools: []string{"list"}, MaxToolCalls: 2, MaxSeconds: 10,
	}})
	if err != nil || len(result.Calls) != 2 || result.Calls[0].ToolCallID != "first" || result.Calls[1].ToolCallID != "second" {
		t.Fatalf("worker: %+v %v", result, err)
	}
}
