// Tests for model-facing internal operation definitions and result retrieval.
package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/results"
	"falco/internal/storage"
	"falco/internal/timers"
)

// TestToolDescriptorsMatchDispatch checks published fields against accepted arguments.
func TestToolDescriptorsMatchDispatch(t *testing.T) {
	ctx := context.Background()
	loop, _, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	tools := toolDescriptors()
	seen := map[string]bool{}
	for _, tool := range tools {
		t.Run(tool.Name, func(t *testing.T) {
			if seen[tool.Name] || tool.Name == "" || tool.Description == "" || len(tool.InputSchema) > 4096 {
				t.Fatalf("invalid descriptor: %#v", tool)
			}
			seen[tool.Name] = true
			var schema struct {
				Type                 string                     `json:"type"`
				Properties           map[string]json.RawMessage `json:"properties"`
				Required             []string                   `json:"required"`
				AdditionalProperties *bool                      `json:"additionalProperties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema.Type != "object" ||
				schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Fatalf("invalid schema: %s (%v)", tool.InputSchema, err)
			}
			fields := map[string]any{}
			for name, raw := range schema.Properties {
				var property struct{ Type string }
				if err := json.Unmarshal(raw, &property); err != nil {
					t.Fatal(err)
				}
				switch property.Type {
				case "string":
					fields[name] = "x"
				case "integer":
					fields[name] = 1
				case "array":
					fields[name] = []string{"x"}
				case "object":
					fields[name] = map[string]any{}
				default:
					t.Fatalf("unknown type %q for %s", property.Type, name)
				}
			}
			encoded, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = loop.dispatch(ctx, tool.Name, encoded)
			if err != nil && (strings.Contains(err.Error(), "operation argument") || strings.Contains(err.Error(), "required operation")) {
				t.Fatalf("declared fields rejected: %v", err)
			}
			fields["unknown"] = true
			encoded, _ = json.Marshal(fields)
			if _, _, err := loop.dispatch(ctx, tool.Name, encoded); err == nil || !strings.Contains(err.Error(), "unknown operation argument") {
				t.Fatalf("unknown field: %v", err)
			}
			delete(fields, "unknown")
			for _, name := range schema.Required {
				value, ok := fields[name]
				if !ok {
					t.Fatalf("required field %s not declared", name)
				}
				delete(fields, name)
				encoded, _ = json.Marshal(fields)
				if _, _, err := loop.dispatch(ctx, tool.Name, encoded); err == nil || !strings.Contains(err.Error(), "missing required") {
					t.Fatalf("missing %s: %v", name, err)
				}
				fields[name] = nil
				encoded, _ = json.Marshal(fields)
				if _, _, err := loop.dispatch(ctx, tool.Name, encoded); err == nil || !strings.Contains(err.Error(), "null operation") {
					t.Fatalf("null %s: %v", name, err)
				}
				fields[name] = value
			}
			for name, value := range fields {
				switch value.(type) {
				case string:
					fields[name] = 123
				default:
					fields[name] = "wrong type"
				}
				encoded, _ = json.Marshal(fields)
				if _, _, err := loop.dispatch(ctx, tool.Name, encoded); err == nil || !strings.Contains(err.Error(), "invalid operation") {
					t.Fatalf("wrong type for %s: %v", name, err)
				}
				fields[name] = value
			}
			if _, ok := fields["tools"]; ok {
				fields["tools"] = []any{nil}
				encoded, _ = json.Marshal(fields)
				if _, _, err := loop.dispatch(ctx, tool.Name, encoded); err == nil || !strings.Contains(err.Error(), "invalid operation array item") {
					t.Fatalf("null array item: %v", err)
				}
			}
		})
	}
	if len(seen) != len(internalTools) {
		t.Fatalf("missing descriptors: %v", seen)
	}
	tools[0].Name = "external"
	tools[0].InputSchema[0] = 'x'
	fresh := toolDescriptors()
	if fresh[0].Name == "external" || !json.Valid(fresh[0].InputSchema) || findTool("external") != nil {
		t.Fatal("model changed shared operation definitions")
	}
}

// TestModelReceivesIndependentDescriptors keeps later requests immutable.
func TestModelReceivesIndependentDescriptors(t *testing.T) {
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if len(req.Tools) != len(internalTools)-7 || req.Tools[0].Name != "spawn" ||
			!json.Valid(req.Tools[0].InputSchema) || req.Tools[0].Description == "" {
			t.Fatalf("model tools: %#v", req.Tools)
		}
		if calls == 1 {
			req.Tools[0].Name = "external"
			req.Tools[0].InputSchema[0] = 'x'
			return ConversationTurn{Call: &ConversationCall{Name: "list", Arguments: []byte(`{"limit":1}`)}}, nil
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, _, id := loopFixture(t, model, loopConfig())
	if answer, err := loop.Run(context.Background(), id); err != nil || answer != "done" || calls != 2 {
		t.Fatalf("run: %q, %v; calls %d", answer, err, calls)
	}
}

// TestReadResultWorstCaseEncoding delivers a maximum-size escaped chunk and continuation.
func TestReadResultWorstCaseEncoding(t *testing.T) {
	ctx := context.Background()
	config := loopConfig()
	config.MaxContextBytes = maxLoopContext
	var resultID string
	var calls int
	text := strings.Repeat("\x01", maxReadBytes)
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		switch calls {
		case 1:
			return ConversationTurn{Call: &ConversationCall{Name: "read_result",
				Arguments: []byte(fmt.Sprintf(`{"result_id":%q,"start":1,"count":16}`, resultID))}}, nil
		case 2:
			if len(req.Messages) != 2 || req.Messages[1].Kind != "tool" {
				t.Fatalf("first read context: %#v", req.Messages)
			}
			var page ChunkPage
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &page); err != nil ||
				len(page.Chunks) != 1 || page.Chunks[0].Text != text || page.NextChunk != 2 {
				t.Fatalf("first read: chunks=%d next=%d err=%v", len(page.Chunks), page.NextChunk, err)
			}
			if len(req.Messages[1].Content) <= maxLoopOutput || len(req.Messages[1].Content) > maxReadOutput {
				t.Fatalf("unexpected encoded size: %d", len(req.Messages[1].Content))
			}
			return ConversationTurn{Call: &ConversationCall{Name: "read_result",
				Arguments: []byte(fmt.Sprintf(`{"result_id":%q,"start":2,"count":16}`, resultID))}}, nil
		default:
			var page ChunkPage
			if len(req.Messages) != 4 {
				t.Fatalf("second read context: %d", len(req.Messages))
			}
			if err := json.Unmarshal([]byte(req.Messages[3].Content), &page); err != nil ||
				len(page.Chunks) != 1 || page.Chunks[0].Text != "tail" || page.NextChunk != 0 {
				t.Fatalf("second read: %#v, %v", page, err)
			}
			return ConversationTurn{Answer: "read complete"}, nil
		}
	})
	loop, db, id := loopFixture(t, model, config)
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	store, err := results.Open(ctx, path, results.Limits{ChunkBytes: maxReadBytes, MaxBytes: maxReadBytes + 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	saved, err := store.Save(ctx, results.Input{
		TaskID: strings.Repeat("\x01", 1024), Tool: strings.Repeat("\x01", 1024), Text: text + "tail",
	})
	if err != nil {
		t.Fatal(err)
	}
	resultID = saved.ID
	if answer, err := loop.Run(ctx, id); err != nil || answer != "read complete" {
		t.Fatalf("read result: %q, %v", answer, err)
	}
}

// TestModelManagesTimers checks the model can create, list and cancel a
// reminder.
func TestModelManagesTimers(t *testing.T) {
	ctx := context.Background()
	calls := 0
	var timerID int64
	runAt := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		last := ""
		if n := len(req.Messages); n > 0 {
			last = req.Messages[n-1].Content
		}
		switch calls {
		case 1:
			// Mixing a reminder with a plugin action is refused back to the model.
			return ConversationTurn{Call: &ConversationCall{Name: "timer_create",
				Arguments: []byte(`{"title":"Stretch","run_at":"` + runAt + `","text":"stand up","instance_id":"x"}`)}}, nil
		case 2:
			if !strings.Contains(last, "either text") {
				t.Fatalf("mixed timer was not refused: %s", last)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "timer_create",
				Arguments: []byte(`{"title":"Stretch","run_at":"` + runAt + `","text":"stand up"}`)}}, nil
		case 3:
			var tm struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal([]byte(last), &tm); err != nil || tm.ID == 0 {
				t.Fatalf("create result: %s", last)
			}
			timerID = tm.ID
			return ConversationTurn{Call: &ConversationCall{Name: "timer_cancel", Arguments: []byte(fmt.Sprintf(`{"id":%d}`, timerID))}}, nil
		case 4:
			return ConversationTurn{Call: &ConversationCall{Name: "timer_list", Arguments: []byte(`{"limit":10}`)}}, nil
		default:
			if !strings.Contains(last, `"status":"cancelled"`) {
				t.Fatalf("timer list: %s", last)
			}
			return ConversationTurn{Answer: "Done."}, nil
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	loop.timers = timers.New(db, nil, timers.Options{})
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "remind me"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." {
		t.Fatalf("run: %q, %v", answer, err)
	}
}
