// Tests for model-facing internal operation definitions and result retrieval.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"falco/internal/mailindex"
	"falco/internal/recordsearch"
	"fmt"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/results"
	"falco/internal/storage"
	"falco/internal/timers"
)

// TestModelSearchesAnotherConversation checks explicit scope and ordered paging.
func TestModelSearchesAnotherConversation(t *testing.T) {
	ctx := context.Background()
	var other string
	var firstID int64
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		switch calls {
		case 1:
			found := false
			for _, tool := range req.Tools {
				if tool.Name == "search_conversation" {
					found = true
				}
			}
			if !found {
				t.Fatal("conversation search descriptor missing")
			}
			return ConversationTurn{Call: &ConversationCall{Name: "search_conversation",
				Arguments: []byte(fmt.Sprintf(`{"conversation_id":%q,"query":"needle","limit":1}`, other))}}, nil
		case 2:
			var hits []inbox.SearchHit
			if len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &hits) != nil ||
				len(hits) != 1 || hits[0].ID != firstID || hits[0].Excerpt != "needle first" {
				t.Fatalf("first search page: %#v", req.Messages)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "search_conversation",
				Arguments: []byte(fmt.Sprintf(`{"conversation_id":%q,"query":"needle","after_id":%d,"limit":1}`, other, firstID))}}, nil
		default:
			var hits []inbox.SearchHit
			if len(req.Messages) != 4 || json.Unmarshal([]byte(req.Messages[3].Content), &hits) != nil ||
				len(hits) != 1 || hits[0].ID <= firstID || hits[0].Excerpt != "needle second" {
				t.Fatalf("second search page: %#v", req.Messages)
			}
			return ConversationTurn{Answer: "Found both."}, nil
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	var err error
	other, err = inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"needle first", "needle second"} {
		if _, err := inbox.Send(ctx, db, inbox.Conversation(other), text); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loop.importInbox(ctx, other); err != nil {
		t.Fatal(err)
	}
	history, err := loop.History(ctx, other, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	firstID = history[0].ID
	decoy, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(decoy), "needle unrelated"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.importInbox(ctx, decoy); err != nil {
		t.Fatal(err)
	}
	pendingID, err := inbox.Send(ctx, db, inbox.Conversation(id), "needle current pending")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the model's current thread empty so it can assert paired search turns.
	if err := inbox.Acknowledge(ctx, db, inbox.Conversation(id), pendingID); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Found both." {
		t.Fatalf("search run: %q, %v", answer, err)
	}
}

// TestConversationSearchLimitsBoundsAndErrors checks output encoding and invalid requests.
func TestConversationSearchLimitsBoundsAndErrors(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	for range maxConversationSearchHits + 1 {
		if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "needle "+strings.Repeat("\x01", 1100)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loop.importInbox(ctx, id); err != nil {
		t.Fatal(err)
	}
	args := []byte(fmt.Sprintf(`{"conversation_id":%q,"query":"needle","limit":8}`, id))
	output, mutating, err := loop.dispatch(ctx, "search_conversation", args)
	if err != nil || mutating || len(output) > maxLoopOutput {
		t.Fatalf("bounded search: %d bytes, mutating=%t, %v", len(output), mutating, err)
	}
	var hits []inbox.SearchHit
	if err := json.Unmarshal([]byte(output), &hits); err != nil || len(hits) != maxConversationSearchHits {
		t.Fatalf("search hits: %d, %v", len(hits), err)
	}
	for _, hit := range hits {
		if !hit.Truncated || len(hit.Excerpt) > inbox.SearchMaxExcerptBytes {
			t.Fatalf("unbounded excerpt: %#v", hit)
		}
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "unimported"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"unimported", "absent"} {
		raw := []byte(fmt.Sprintf(`{"conversation_id":%q,"query":%q,"limit":1}`, id, query))
		output, _, err := loop.dispatch(ctx, "search_conversation", raw)
		var empty []inbox.SearchHit
		if err != nil || output != "[]" || json.Unmarshal([]byte(output), &empty) != nil || len(empty) != 0 {
			t.Fatalf("unexpected match for %s: %s, %v", query, output, err)
		}
	}
	for _, raw := range []string{
		fmt.Sprintf(`{"conversation_id":%q,"query":"needle","limit":9}`, id),
		fmt.Sprintf(`{"conversation_id":%q,"query":"needle","limit":0}`, id),
		fmt.Sprintf(`{"conversation_id":%q,"query":"needle","limit":1,"after_id":-1}`, id),
		fmt.Sprintf(`{"conversation_id":%q,"query":"","limit":1}`, id),
		fmt.Sprintf(`{"conversation_id":%q,"query":%q,"limit":1}`, id, strings.Repeat("x", inbox.SearchMaxQueryBytes+1)),
	} {
		if _, mutating, err := loop.dispatch(ctx, "search_conversation", []byte(raw)); err == nil || mutating {
			t.Fatalf("invalid search accepted: %s, %v", raw, err)
		}
	}
	if _, mutating, err := loop.dispatch(ctx, "search_conversation",
		[]byte(`{"conversation_id":"missing","query":"needle","limit":1}`)); !errors.Is(err, inbox.ErrNotFound) || mutating {
		t.Fatalf("missing conversation search: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := loop.dispatch(cancelled, "search_conversation", args); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search: %v", err)
	}
}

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
		if len(req.Tools) != len(internalTools)-9 || req.Tools[0].Name != "spawn" ||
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

// fakeRecordSearch records what the loop asked and returns one fixed hit.
type fakeRecordSearch struct {
	available bool
	asked     string
}

func (f *fakeRecordSearch) Available(context.Context) bool { return f.available }
func (f *fakeRecordSearch) Search(_ context.Context, workspace, query string, _, _ int, _ string) (recordsearch.Page, error) {
	f.asked = workspace + "|" + query
	return recordsearch.Page{Hits: []recordsearch.Hit{{Plugin: "P", Collection: "c", RecordID: "r", Field: "f", Excerpt: "text"}}, Untrusted: true, Notice: recordsearch.Notice}, nil
}

// TestSearchRecordsTool checks the tool is offered only when records are
// searchable, validates its arguments, and returns the page marked untrusted.
func TestSearchRecordsTool(t *testing.T) {
	ctx := context.Background()
	loop, _, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	has := func() bool {
		tools, _ := loop.tools(ctx)
		for _, tool := range tools {
			if tool.Name == "search_records" {
				return true
			}
		}
		return false
	}
	if has() || loop.toolAllowed("search_records") {
		t.Fatal("tool offered without a record search")
	}
	fake := &fakeRecordSearch{}
	loop.recordSearch = fake
	if has() {
		t.Fatal("tool offered with nothing to search")
	}
	fake.available = true
	if !has() || !loop.toolAllowed("search_records") {
		t.Fatal("tool missing")
	}
	out, mutating, err := loop.dispatch(ctx, "search_records", []byte(`{"query":"dentist","limit":5}`))
	if err != nil || mutating || !strings.Contains(out, `"untrusted":true`) || fake.asked != "|dentist" {
		t.Fatalf("dispatch: %q %v %v asked=%q", out, mutating, err, fake.asked)
	}
	for _, bad := range []string{`{"query":"x","limit":0}`, `{"query":"x","limit":21}`, `{"query":"x","limit":1,"extra":1}`, `{"limit":1}`} {
		if _, _, err := loop.dispatch(ctx, "search_records", []byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// fakeMailSearch returns one fixed page and says whether any mail is searchable.
type fakeMailSearch struct{ available bool }

func (f *fakeMailSearch) MailSearchAvailable(context.Context) bool { return f.available }
func (f *fakeMailSearch) SearchMail(context.Context, string, int, int, string) (mailindex.Page, error) {
	return mailindex.Page{Hits: []mailindex.Hit{{MessageID: 7, Excerpt: "text"}}, Untrusted: true, Notice: mailindex.Notice}, nil
}

// TestSearchMessagesTool checks the tool is offered only when some account's
// mail can be searched and that its page is marked untrusted.
func TestSearchMessagesTool(t *testing.T) {
	ctx := context.Background()
	loop, _, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	has := func() bool {
		tools, _ := loop.tools(ctx)
		for _, tool := range tools {
			if tool.Name == "search_messages" {
				return true
			}
		}
		return false
	}
	if has() || loop.toolAllowed("search_messages") {
		t.Fatal("tool offered without a mail search")
	}
	fake := &fakeMailSearch{}
	loop.mailSearch = fake
	if has() {
		t.Fatal("tool offered with nothing to search")
	}
	fake.available = true
	out, _, err := loop.dispatch(ctx, "search_messages", []byte(`{"query":"x","limit":5}`))
	if !has() || err != nil || !strings.Contains(out, `"untrusted":true`) || !strings.Contains(out, `"message_id":7`) {
		t.Fatalf("dispatch: %q %v", out, err)
	}
	if _, _, err := loop.dispatch(ctx, "search_messages", []byte(`{"query":"x","limit":99}`)); err == nil {
		t.Fatal("accepted a bad limit")
	}
}
