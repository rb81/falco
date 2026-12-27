// Tests for model-facing internal operation definitions and result retrieval.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/notices"
	"falco/internal/nowctx"
	"falco/internal/plugins"
	"falco/internal/results"
	"falco/internal/secrets"
	"falco/internal/skills"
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
				var property struct {
					Type  string `json:"type"`
					Items struct {
						Type string `json:"type"`
					} `json:"items"`
				}
				if err := json.Unmarshal(raw, &property); err != nil {
					t.Fatal(err)
				}
				switch property.Type {
				case "string":
					fields[name] = "x"
				case "integer":
					fields[name] = 1
				case "boolean":
					fields[name] = true
				case "array":
					if property.Items.Type == "object" {
						fields[name] = []map[string]any{{}}
					} else {
						fields[name] = []string{"x"}
					}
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
		if len(req.Tools) != len(internalTools)-34 || req.Tools[0].Name != "spawn" ||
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

// TestModelReviewsLateTimer checks the model can run or discard a timer that
// is waiting for review through the timer_run and timer_discard tools.
func TestModelReviewsLateTimer(t *testing.T) {
	ctx := context.Background()
	calls := 0
	var runID, dropID int64
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		last := ""
		if n := len(req.Messages); n > 0 {
			last = req.Messages[n-1].Content
		}
		switch calls {
		case 1:
			return ConversationTurn{Call: &ConversationCall{Name: "timer_run", Arguments: []byte(fmt.Sprintf(`{"id":%d}`, runID))}}, nil
		case 2:
			if !strings.Contains(last, `"status":"done"`) {
				t.Fatalf("run result: %s", last)
			}
			return ConversationTurn{Call: &ConversationCall{Name: "timer_discard", Arguments: []byte(fmt.Sprintf(`{"id":%d}`, dropID))}}, nil
		case 3:
			return ConversationTurn{Call: &ConversationCall{Name: "timer_list", Arguments: []byte(`{"limit":10}`)}}, nil
		default:
			if !strings.Contains(last, `"status":"missed"`) {
				t.Fatalf("timer list: %s", last)
			}
			return ConversationTurn{Answer: "Done."}, nil
		}
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	var notified []string
	loop.timers = timers.New(db, nil, timers.Options{Notify: func(_ context.Context, _, text string) error {
		notified = append(notified, text)
		return nil
	}})
	for _, target := range []*int64{&runID, &dropID} {
		tm, err := loop.timers.Create(ctx, timers.CreateInput{ConversationID: id, Text: "stand up",
			Title: "Stretch", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
		if err != nil {
			t.Fatal(err)
		}
		// Put the timer in review as a late sweep would have offered it.
		if _, err := db.ExecContext(ctx, `UPDATE timers SET status='review', run_at=? WHERE id=?`,
			time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), tm.ID); err != nil {
			t.Fatal(err)
		}
		*target = tm.ID
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "review the late timers"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if len(notified) != 1 || !strings.Contains(notified[0], "stand up") {
		t.Fatalf("notified: %v", notified)
	}
	if got, _ := loop.timers.Get(ctx, runID); got.Status != timers.StatusDone {
		t.Fatalf("run timer: %+v", got)
	}
	if got, _ := loop.timers.Get(ctx, dropID); got.Status != timers.StatusMissed {
		t.Fatalf("dropped timer: %+v", got)
	}
}

// TestModelViewsNotices checks the notices tool views unseen notices and marks
// them seen, and that the floating prompt notice shows only while any are
// unseen.
func TestModelViewsNotices(t *testing.T) {
	ctx := context.Background()
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		last := ""
		if n := len(req.Messages); n > 0 {
			last = req.Messages[n-1].Content
		}
		switch calls {
		case 1:
			if req.SystemNotice == "" {
				t.Fatal("no floating notice while a notice is unseen")
			}
			return ConversationTurn{Call: &ConversationCall{Name: "notices", Arguments: []byte(`{"limit":10}`)}}, nil
		case 2:
			if !strings.Contains(last, "Timer one") {
				t.Fatalf("view result: %s", last)
			}
			if req.SystemNotice != "" {
				t.Fatal("floating notice still shown after the notice was seen")
			}
			return ConversationTurn{Answer: "Done."}, nil
		}
		return ConversationTurn{Answer: "Done."}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	ns := notices.New(db, notices.Options{})
	loop.notices = ns
	if _, err := ns.Insert(ctx, notices.Input{OwnerType: "timer", OwnerID: "1", Title: "Timer one", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "check notices"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if n, err := ns.CountUnseen(ctx); err != nil || n != 0 {
		t.Fatalf("unseen after view = %d, %v", n, err)
	}
}

// TestModelDecidesNotice checks the notice_decide tool records the decision
// through the injected handler and refuses bad decisions.
func TestModelDecidesNotice(t *testing.T) {
	ctx := context.Background()
	calls := 0
	var gotID int64
	var gotDecision string
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		last := ""
		if n := len(req.Messages); n > 0 {
			last = req.Messages[n-1].Content
		}
		switch calls {
		case 1:
			return ConversationTurn{Call: &ConversationCall{Name: "notice_decide", Arguments: []byte(`{"id":7,"decision":"ignore"}`)}}, nil
		case 2:
			return ConversationTurn{Call: &ConversationCall{Name: "notice_decide", Arguments: []byte(`{"id":7,"decision":"maybe"}`)}}, nil
		case 3:
			if !strings.Contains(last, "action or ignore") {
				t.Fatalf("bad decision not refused: %s", last)
			}
			return ConversationTurn{Answer: "Done."}, nil
		}
		return ConversationTurn{Answer: "Done."}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	loop.decideNotice = func(_ context.Context, noticeID int64, decision string) error {
		gotID, gotDecision = noticeID, decision
		return nil
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "decide"); err != nil {
		t.Fatal(err)
	}
	if answer, err := loop.Run(ctx, id); err != nil || answer != "Done." {
		t.Fatalf("run: %q, %v", answer, err)
	}
	if gotID != 7 || gotDecision != "ignore" {
		t.Fatalf("decided %d %q", gotID, gotDecision)
	}
}

type scheduledSendPerf struct {
	instance string
	op       string
	args     []byte
}

// Perform records the operation that a due timer would hand to its performer.
func (p *scheduledSendPerf) Perform(_ context.Context, instance, op string, args []byte, _ string) (string, error) {
	p.instance, p.op, p.args = instance, op, append([]byte(nil), args...)
	return "ok", nil
}

// Schedulable accepts only the fixed send operation used by this test.
func (p *scheduledSendPerf) Schedulable(_ context.Context, instance, op string) bool {
	return instance == "mail" && op == "send"
}

// TestScheduleSendIsTypedAndOneShot checks safe account discovery, fixed send
// dispatch and the per-envelope limit without changing legacy timer_create.
func TestScheduleSendIsTypedAndOneShot(t *testing.T) {
	ctx := context.Background()
	loop, db, conversationID := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	path, err := storage.DatabasePath(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(filepath.Dir(path), "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	secretStore, err := secrets.Initialize(ctx, db, filepath.Join(keys, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	pluginStore := plugins.NewStore(db, secretStore, skills.New(db))
	plugin, err := pluginStore.InstallBuiltIn(ctx, `/*
---
id: schedule-test
name: Schedule test
version: 1.0.0
adapter: channel
purpose: Test scheduled sending.
identifiers: [email]
permissions:
  helpers: [log]
---
*/
throw new Error('not executed');`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pluginStore.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "mail", PluginID: plugin.ID, PluginVersion: plugin.Version, Name: "Work",
		Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	perf := &scheduledSendPerf{}
	loop.timers = timers.New(db, perf, timers.Options{Now: func() time.Time { return now }})
	loop.scheduleAccounts = func(context.Context) ([]ScheduleAccount, error) {
		return []ScheduleAccount{
			{ID: "mail", Name: "Work", SendAvailable: true},
			{ID: "inbox", Name: "Receive only", SendAvailable: false},
		}, nil
	}
	loop.scheduleSchema = json.RawMessage(`{"type":"object","properties":{"recipients":{"type":"array"},"body":{"type":"string"}}}`)
	loop.scheduleOwnerZone = func(ctx context.Context) (string, error) {
		settings, err := loop.instructions.GetContext(ctx)
		return settings.Timezone, err
	}
	tools, err := loop.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hasAccounts, hasSchedule, hasLegacyTimer := false, false, false
	for _, tool := range tools {
		hasAccounts = hasAccounts || tool.Name == "channel_accounts"
		hasSchedule = hasSchedule || tool.Name == "schedule_send"
		hasLegacyTimer = hasLegacyTimer || tool.Name == "timer_create"
		if tool.Name == "schedule_send" {
			for _, guidance := range []string{
				"direct user request authorizes only the exact user-supplied payload",
				"composed or materially changed the recipients or content",
				"exact account, time, zone, recipients, subject, body and attachments",
				"explicit confirmation before dispatch",
			} {
				if !strings.Contains(tool.Description, guidance) {
					t.Errorf("schedule_send description missing %q", guidance)
				}
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			var source struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(loop.scheduleSchema, &source); err != nil {
				t.Fatal(err)
			}
			for name, property := range source.Properties {
				var got, want any
				if err := json.Unmarshal(schema.Properties[name], &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(property, &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s schema differs from channel adapter: %#v", name, got)
				}
			}
		}
	}
	if !hasAccounts || !hasSchedule || !hasLegacyTimer {
		t.Fatalf("scheduled tools = %#v", tools)
	}
	accountsJSON, _, err := loop.dispatchForConversation(ctx, conversationID, "channel_accounts", []byte(`{}`))
	if err != nil || accountsJSON != `[{"id":"mail","name":"Work","send_available":true},{"id":"inbox","name":"Receive only","send_available":false}]` {
		t.Fatalf("accounts = %s, %v", accountsJSON, err)
	}
	localTime := now.Add(time.Hour).Format("2006-01-02T15:04")
	input := fmt.Sprintf(`{"account_id":"mail","local_time":%q,"recipients":[{"identifier":"ann@example.com"}],"body":"hello"}`, localTime)
	badAccount := strings.Replace(input, `"account_id":"mail"`, `"account_id":"inbox"`, 1)
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(badAccount)); err == nil ||
		!strings.Contains(err.Error(), "not available") {
		t.Fatalf("unavailable account = %v", err)
	}
	out, mutating, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(input))
	if err != nil || !mutating {
		t.Fatalf("schedule_send = %s, %v, mutating=%t", out, err, mutating)
	}
	var result struct {
		Timer struct {
			ID     int64  `json:"id"`
			RunAt  string `json:"run_at"`
			Status string `json:"status"`
		} `json:"timer"`
		LocalTime  string      `json:"local_time"`
		TimeZone   string      `json:"time_zone"`
		Candidates []time.Time `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Timer.ID < 1 || result.Timer.Status != timers.StatusPending ||
		result.LocalTime != localTime || result.TimeZone != "UTC" || len(result.Candidates) != 1 {
		t.Fatalf("scheduled timer = %+v", result)
	}
	if perf.instance != "" {
		t.Fatal("timer creation performed the send")
	}
	persisted, err := loop.timers.Get(ctx, result.Timer.ID)
	if err != nil || persisted.InstanceID != "mail" || persisted.Operation != "send" || persisted.EverySeconds != 0 ||
		persisted.LocalTime != localTime || persisted.TimeZone != "UTC" || persisted.RunAt != now.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("persisted timer = %+v, %v", persisted, err)
	}
	var message struct {
		Recipients []struct {
			Identifier string `json:"identifier"`
		} `json:"recipients"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(persisted.Args, &message); err != nil {
		t.Fatalf("timer args are invalid: %v", err)
	}
	if len(message.Recipients) != 1 || message.Recipients[0].Identifier != "ann@example.com" || message.Body != "hello" {
		t.Fatalf("scheduled send args = %+v", message)
	}

	large := fmt.Sprintf(`{"account_id":"mail","local_time":%q,"time_zone":"UTC","recipients":[{"identifier":"ann@example.com"}],"body":%q}`,
		localTime, strings.Repeat("x", maxScheduleEnvelopeBytes))
	if len(large) >= maxLoopArgument {
		t.Fatalf("test request exceeds existing argument limit: %d", len(large))
	}
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(large)); err == nil ||
		!strings.Contains(err.Error(), "30 KiB") {
		t.Fatalf("oversized envelope = %v", err)
	}
	timersList, err := loop.timers.List(ctx, true, 10)
	if err != nil || len(timersList) != 1 {
		t.Fatalf("oversized request stored a timer: %+v %v", timersList, err)
	}
	// Whitespace is part of the original envelope, even though normalization
	// would remove it. Exactly 30 KiB is accepted; one byte more is refused.
	padded := strings.Repeat(" ", maxScheduleEnvelopeBytes-len(input)) + input
	if _, err := loop.canonicalCall("schedule_send", []byte(padded)); err != nil {
		t.Fatalf("exact boundary = %v", err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(padded)); err != nil {
		t.Fatalf("exact boundary dispatch = %v", err)
	}
	if _, err := loop.canonicalCall("schedule_send", []byte(" "+padded)); err == nil || !strings.Contains(err.Error(), "30 KiB") {
		t.Fatalf("oversize raw call = %v", err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(" "+padded)); err == nil || !strings.Contains(err.Error(), "30 KiB") {
		t.Fatalf("oversize raw dispatch = %v", err)
	}
	expanded := strings.Replace(input, `"body":"hello"`, `"body":"`+strings.Repeat("<", 5150)+`"`, 1)
	canonical, err := loop.canonicalCall("schedule_send", []byte(expanded))
	if err != nil || len(expanded) >= maxScheduleEnvelopeBytes || len(canonical) > len(expanded) {
		t.Fatalf("raw-envelope canonicalization: raw=%d canonical=%d err=%v", len(expanded), len(canonical), err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(expanded)); err != nil {
		t.Fatalf("small raw envelope was rejected after normalization: %v", err)
	}
	escapeHeavy := fmt.Sprintf(`{"account_id":"mail","local_time":%q,"recipients":[{"identifier":"ann@example.com"}],"body":%q}`,
		localTime, strings.Repeat("<", 11_000))
	if len(escapeHeavy) >= maxScheduleEnvelopeBytes {
		t.Fatalf("escape-heavy request exceeds schedule limit: %d", len(escapeHeavy))
	}
	if _, err := loop.canonicalCall("schedule_send", []byte(escapeHeavy)); err != nil {
		t.Fatalf("small raw envelope was rejected after JSON escaping: %v", err)
	}
	before, err := loop.timers.List(ctx, true, 100)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err = loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(escapeHeavy))
	if err != nil {
		t.Fatalf("small escape-heavy envelope was rejected: %v", err)
	}
	if strings.Contains(out, strings.Repeat("<", 100)) {
		t.Fatal("schedule result echoed the message body")
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	persistedEscape, err := loop.timers.Get(ctx, result.Timer.ID)
	if err != nil || len(persistedEscape.Args) > timers.MaxArgsBytes {
		t.Fatalf("escape-heavy timer args length=%d, err=%v", len(persistedEscape.Args), err)
	}
	var persistedMessage struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(persistedEscape.Args, &persistedMessage); err != nil ||
		persistedMessage.Body != strings.Repeat("<", 11_000) {
		t.Fatalf("escape-heavy message changed: body length=%d, err=%v", len(persistedMessage.Body), err)
	}
	after, err := loop.timers.List(ctx, true, 100)
	if err != nil || len(after) != len(before)+1 {
		t.Fatalf("escape-heavy request timer count: before=%d after=%d err=%v", len(before), len(after), err)
	}

	if err := loop.instructions.SetContext(ctx, nowctx.Settings{Timezone: "America/New_York"}); err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	wall := now.Add(2 * time.Hour).In(location).Format("2006-01-02T15:04")
	ownerInput := fmt.Sprintf(`{"account_id":"mail","local_time":%q,"recipients":[{"identifier":"ann@example.com"}],"body":"hello"}`, wall)
	out, _, err = loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(ownerInput))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.TimeZone != "America/New_York" || result.LocalTime != wall ||
		result.Timer.RunAt != now.Add(2*time.Hour).Format(time.RFC3339) {
		t.Fatalf("saved owner zone = %+v, %v", result, err)
	}
	override := fmt.Sprintf(`{"account_id":"mail","local_time":%q,"time_zone":"UTC","recipients":[{"identifier":"ann@example.com"}],"body":"hello"}`,
		now.Add(10*time.Hour).Format("2006-01-02T15:04"))
	out, _, err = loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(override))
	if err != nil {
		t.Fatalf("explicit zone = %v", err)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.TimeZone != "UTC" {
		t.Fatalf("explicit zone = %+v, %v", result, err)
	}
	invalidZone := strings.Replace(override, `"time_zone":"UTC"`, `"time_zone":"Not/A_Zone"`, 1)
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(invalidZone)); !errors.Is(err, timers.ErrInvalid) {
		t.Fatalf("invalid explicit zone = %v", err)
	}
	loop.scheduleOwnerZone = func(context.Context) (string, error) { return "", errors.New("settings unavailable") }
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(ownerInput)); err == nil ||
		!strings.Contains(err.Error(), "settings unavailable") {
		t.Fatalf("owner-zone read failure = %v", err)
	}
	if _, _, err := loop.dispatchForConversation(ctx, conversationID, "schedule_send", []byte(override)); err != nil {
		t.Fatalf("explicit zone must not read owner settings: %v", err)
	}
}

// TestAmbiguousTimeFeedback preserves both choices in the model-visible error.
func TestAmbiguousTimeFeedback(t *testing.T) {
	_, err := timers.ResolveLocalTime("2026-11-01T01:30", "America/New_York", "", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if !errors.Is(err, timers.ErrLocalTimeAmbiguous) {
		t.Fatal(err)
	}
	feedback, ok := recoverableOperationError(err)
	if !ok || !strings.Contains(feedback, "-04:00") || !strings.Contains(feedback, "-05:00") {
		t.Fatalf("fold feedback = %q, recoverable=%t", feedback, ok)
	}
}

// TestRunSurvivesUnboundSkillID checks a Loop.Run whose model calls
// load_skill with an unbound skill_id: the error is stored as a JSON error
// tool result and the run carries on to its answer instead of dying.
func TestRunSurvivesUnboundSkillID(t *testing.T) {
	ctx := context.Background()
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{
				Name: "load_skill", Arguments: []byte(`{"skill_id":"nope"}`),
			}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Kind != "tool" || last.Name != "load_skill" ||
			!strings.Contains(last.Content, `"error"`) || !strings.Contains(last.Content, "nope") {
			t.Fatalf("model did not see the error feedback: %#v", last)
		}
		return ConversationTurn{Answer: "recovered"}, nil
	})
	base, db, id := loopFixture(t, model, loopConfig())
	store := skills.New(db)
	if err := store.SeedBundle(ctx, []skills.CoreSkill{
		{ID: "document-create", Version: "1", Text: "core rules text"},
	}); err != nil {
		t.Fatal(err)
	}
	loop, err := NewLoop(ctx, db, base.gateway, model, loopConfig(),
		WithSkills(store, map[string]string{"document-create": "document_create"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "recovered" {
		t.Fatalf("run: %q, %v", answer, err)
	}
}
