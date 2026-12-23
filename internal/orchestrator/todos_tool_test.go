// Tests for the chat agent's eight To-dos tools: the full flow with stable
// ids and card markers, strict argument validation, mutating flags, the tools
// list hiding, and the todos search area.
package orchestrator

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/cards"
	"falco/internal/content"
	"falco/internal/inbox"
	"falco/internal/storage"
	"falco/internal/todos"
)

// todosLoop returns a loop with a To-dos service and one conversation.
func todosLoop(t *testing.T) (*Loop, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "todos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conv, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	cardSvc := cards.NewService(db, nil, nil, nil)
	svc := todos.New(db, todos.Options{Content: content.New(db), Cards: cardSvc})
	return &Loop{db: db, gateway: &Gateway{}, todos: svc}, conv
}

// run calls one todos tool and decodes the JSON value.
func run(t *testing.T, l *Loop, conv, name, args string) (map[string]any, bool, error) {
	t.Helper()
	raw, mut, err := l.todosTool(context.Background(), conv, name, []byte(args))
	var m map[string]any
	if raw != nil {
		b, _ := json.Marshal(raw)
		_ = json.Unmarshal(b, &m)
	}
	return m, mut, err
}

// TestTodosToolFlow runs the eight tools end to end.
func TestTodosToolFlow(t *testing.T) {
	ctx := context.Background()
	l, conv := todosLoop(t)

	g, mut, err := run(t, l, conv, "add_group", `{"name":"Trip","description":"Lisbon"}`)
	if err != nil || !mut {
		t.Fatalf("add_group: %v %v", g, err)
	}
	group := g["group"].(map[string]any)
	gid := group["id"].(string)
	if len(gid) != 32 {
		t.Fatalf("group id: %q", gid)
	}
	if card, _ := g["card"].(string); !strings.HasPrefix(card, "![Trip](card:") {
		t.Fatalf("add_group must return the group card marker: %v", g["card"])
	}

	list, mut, err := run(t, l, conv, "list_groups", `{"limit":10}`)
	if err != nil || mut || list["total"].(float64) != 1 {
		t.Fatalf("list_groups: %v %v %v", list, mut, err)
	}

	if _, _, err := run(t, l, conv, "edit_group", `{"group_id":"`+gid+`","name":"Trip 2"}`); err != nil {
		t.Fatalf("edit_group: %v", err)
	}

	tk, mut, err := run(t, l, conv, "add_task", `{"group_id":"`+gid+`","title":"Book flight","due_at":"2026-12-20T09:00:00+01:00","due_zone":"Europe/Berlin","priority":"high","prereqs":[]}`)
	if err != nil || !mut {
		t.Fatalf("add_task: %v %v", tk, err)
	}
	task := tk["task"].(map[string]any)
	tid := task["id"].(string)
	if task["status"] != "open" || task["priority"] != "high" || task["overdue"] != true {
		t.Fatalf("task view: %v", task)
	}
	if card, _ := tk["card"].(string); !strings.HasPrefix(card, "![Book flight](card:") {
		t.Fatalf("add_task must return the task card marker: %v", tk["card"])
	}

	tk2, _, err := run(t, l, conv, "add_task", `{"group_id":"`+gid+`","title":"Visa","prereqs":["`+tid+`"]}`)
	if err != nil {
		t.Fatalf("add_task with prereq: %v", err)
	}
	tid2 := tk2["task"].(map[string]any)["id"].(string)

	lt, _, err := run(t, l, conv, "list_tasks", `{"group_id":"`+gid+`","limit":10}`)
	if err != nil || lt["total"].(float64) != 2 {
		t.Fatalf("list_tasks: %v %v", lt, err)
	}
	tasks := lt["tasks"].([]any)
	if tasks[0].(map[string]any)["id"] != tid {
		t.Fatalf("order: %v", tasks)
	}

	one, _, err := run(t, l, conv, "list_tasks", `{"task_id":"`+tid2+`","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if one["task"].(map[string]any)["prereqs"].([]any)[0] != tid {
		t.Fatalf("task prereqs: %v", one["task"])
	}
	if card, _ := one["card"].(string); !strings.HasPrefix(card, "![Visa](card:") {
		t.Fatalf("list_tasks task_id must return the card: %v", one["card"])
	}

	if _, mut, err := run(t, l, conv, "edit_task", `{"task_id":"`+tid+`","status":"completed"}`); err != nil || !mut {
		t.Fatalf("edit_task: %v %v", err, mut)
	}
	one, _, _ = run(t, l, conv, "list_tasks", `{"task_id":"`+tid+`","limit":1}`)
	if one["task"].(map[string]any)["status"] != "completed" || one["task"].(map[string]any)["overdue"] != false {
		t.Fatalf("completed task: %v", one["task"])
	}

	del, mut, err := run(t, l, conv, "delete_task", `{"task_id":"`+tid2+`"}`)
	if err != nil || !mut || !strings.Contains(del["note"].(string), "restored") {
		t.Fatalf("delete_task: %v %v %v", del, mut, err)
	}
	lt, _, _ = run(t, l, conv, "list_tasks", `{"group_id":"`+gid+`","limit":10}`)
	if lt["total"].(float64) != 1 {
		t.Fatalf("archived task hidden: %v", lt)
	}

	delg, mut, err := run(t, l, conv, "delete_group", `{"group_id":"`+gid+`"}`)
	if err != nil || !mut || !strings.Contains(delg["note"].(string), "restored") {
		t.Fatalf("delete_group: %v %v %v", delg, mut, err)
	}
	list, _, _ = run(t, l, conv, "list_groups", `{"limit":10}`)
	if list["total"].(float64) != 0 {
		t.Fatalf("archived group hidden: %v", list)
	}
	_ = ctx
}

// TestTodosToolValidation checks strict schemas: unknown, null and trailing
// arguments, missing required fields, bad enums, bounds and bad ids.
func TestTodosToolValidation(t *testing.T) {
	l, conv := todosLoop(t)
	bad := []struct{ name, args string }{
		{"add_group", `{"name":"g","extra":1}`},
		{"add_group", `{"name":null}`},
		{"add_group", `{"name":"g"} trailing`},
		{"add_group", `{}`},
		{"list_groups", `{"limit":51}`},
		{"list_groups", `{"limit":0}`},
		{"list_groups", `{"limit":5,"archived":"nope"}`},
		{"list_tasks", `{"limit":5}`},
		{"add_task", `{"group_id":"x","title":"t","priority":"urgent"}`},
		{"add_task", `{"group_id":"x","title":"t","due_at":"tomorrow"}`},
		{"edit_task", `{"task_id":"x","status":"done"}`},
		{"delete_group", `{"group_id":"nothex"}`},
	}
	for _, tc := range bad {
		if _, _, err := run(t, l, conv, tc.name, tc.args); err == nil {
			t.Fatalf("%s accepted bad args %s", tc.name, tc.args)
		}
	}
	// Unknown ids fail.
	if _, _, err := run(t, l, conv, "delete_task", `{"task_id":"`+strings.Repeat("a", 32)+`"}`); err == nil {
		t.Fatal("unknown task id must fail")
	}
}

// TestTodosToolsHidden checks the eight tools appear only when configured.
func TestTodosToolsHidden(t *testing.T) {
	ctx := context.Background()
	l, _ := todosLoop(t)
	names := map[string]bool{}
	descs, err := l.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range descs {
		names[d.Name] = true
	}
	for _, want := range []string{"list_groups", "add_group", "edit_group", "delete_group", "list_tasks", "add_task", "edit_task", "delete_task"} {
		if !names[want] {
			t.Fatalf("tool %s missing when todos configured", want)
		}
	}
	l.todos = nil
	descs, err = l.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range descs {
		if strings.HasSuffix(d.Name, "group") || strings.HasSuffix(d.Name, "task") || strings.HasPrefix(d.Name, "list_tasks") {
			t.Fatalf("tool %s must be hidden without todos", d.Name)
		}
	}
	if _, _, err := l.todosTool(ctx, "conv", "add_group", []byte(`{"name":"g"}`)); err == nil {
		t.Fatal("call without a todos service must fail")
	}
}

// TestSearchTodosArea checks the todos area of the unified search.
func TestSearchTodosArea(t *testing.T) {
	ctx := context.Background()
	l, conv := todosLoop(t)
	g, err := l.todos.CreateGroup(ctx, "Trip", "packing for Lisbon")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.todos.CreateTask(ctx, todos.TaskInput{GroupID: g.ID, Title: "Book flight"}); err != nil {
		t.Fatal(err)
	}
	out, err := l.searchTool(ctx, conv, []byte(`{"query":"flight","areas":["todos"],"limit":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Hits) != 1 || out.Hits[0].Area != "todos" || out.Hits[0].GroupID != g.ID || out.Hits[0].Untrusted != true {
		t.Fatalf("todos hit: %+v", out.Hits)
	}
	if _, err := l.searchTool(ctx, conv, []byte(`{"query":"x","areas":["bogus"],"limit":5}`)); err == nil {
		t.Fatal("unknown area must fail")
	}
}

// TestTodosFeedbackIsRecoverable checks To-dos domain errors are plain,
// fixable feedback that does not end the run.
func TestTodosFeedbackIsRecoverable(t *testing.T) {
	err := todosFeedback{todos.ErrInvalid}
	if msg, ok := recoverableOperationError(err); !ok || !strings.Contains(msg, "invalid") {
		t.Fatalf("todosFeedback must be recoverable: %q %v", msg, ok)
	}
	// And the dispatch wrapper marks such failures non-mutating.
	l, conv := todosLoop(t)
	_, mut, derr := l.dispatchForConversation(context.Background(), conv, "list_groups", []byte(`{"limit":0}`))
	if derr == nil || mut {
		t.Fatalf("bad limit: err=%v mutating=%v", derr, mut)
	}
	if _, ok := recoverableOperationError(derr); !ok {
		t.Fatalf("bad-limit error must be recoverable feedback: %v", derr)
	}
}
