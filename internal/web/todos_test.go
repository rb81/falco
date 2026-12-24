// Tests for the To-dos API: group and task lifecycle, paging and filters,
// stale-version conflicts, archive/restore, due-time resolution, and refusal
// of bad input, bad ids and unknown fields.
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/storage"
	"falco/internal/todos"
)

// todosServer builds a Server with a To-dos service on a fresh database.
func todosServer(t *testing.T) (*Server, *http.ServeMux) {
	t.Helper()
	s, m, _ := todosServerDB(t)
	return s, m
}

// todosServerDB is todosServer and also returns the database, for tests that
// need to break storage on purpose.
func todosServerDB(t *testing.T) (*Server, *http.ServeMux, *sql.DB) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{d: Deps{Todos: todos.New(db, todos.Options{Content: content.New(db)})}}
	m := http.NewServeMux()
	s.todosRoutes(m)
	return s, m, db
}

// todoCall sends a JSON request and returns the code and body.
func todoCall(m *http.ServeMux, method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// idOf extracts the "id" field of a JSON reply.
func idOf(t *testing.T, body string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("reply is not JSON: %s", body)
	}
	id, _ := m["id"].(string)
	if len(id) != 32 {
		t.Fatalf("no 32-char id in reply: %s", body)
	}
	return id
}

// TestTodosLifecycle walks one group and its tasks through every endpoint.
func TestTodosLifecycle(t *testing.T) {
	_, m := todosServer(t)
	code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"Trip","description":"Lisbon"}`)
	if code != 201 {
		t.Fatalf("add group: %d %s", code, body)
	}
	gid := idOf(t, body)

	if code, body = todoCall(m, "GET", "/api/todos/groups?limit=20", ""); code != 200 || !strings.Contains(body, `"total":1`) {
		t.Fatalf("list groups: %d %s", code, body)
	}
	if code, body = todoCall(m, "GET", "/api/todos/groups/"+gid, ""); code != 200 || !strings.Contains(body, `"name":"Trip"`) {
		t.Fatalf("get group: %d %s", code, body)
	}
	if code, body = todoCall(m, "PUT", "/api/todos/groups/"+gid, `{"name":"Trip 2"}`); code != 200 || !strings.Contains(body, `"name":"Trip 2"`) {
		t.Fatalf("edit group: %d %s", code, body)
	}
	// A stale updated_at is a 409.
	if code, _ = todoCall(m, "PUT", "/api/todos/groups/"+gid, `{"name":"X","updated_at":"2000-01-01T00:00:00Z"}`); code != 409 {
		t.Fatalf("stale group edit: %d", code)
	}

	// Create a task with a local due time resolved in its zone.
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks",
		`{"title":"Book flight","priority":"high","due_local":"2026-12-24T09:00","due_zone":"Europe/Berlin"}`)
	if code != 201 || !strings.Contains(body, `"due_at":"2026-12-24T08:00:00Z"`) || !strings.Contains(body, `"due_zone":"Europe/Berlin"`) {
		t.Fatalf("add task with local due: %d %s", code, body)
	}
	tid := idOf(t, body)

	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"Visa","prereqs":["`+tid+`"]}`)
	if code != 201 {
		t.Fatalf("add task with prereq: %d %s", code, body)
	}
	tid2 := idOf(t, body)
	// A cycle is refused.
	if code, _ = todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"prereqs":["`+tid2+`"]}`); code != 400 {
		t.Fatalf("cycle: %d", code)
	}
	// Edit status and clear the due time.
	code, body = todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"status":"completed","due_at":""}`)
	if code != 200 || !strings.Contains(body, `"status":"completed"`) || strings.Contains(body, `"due_at"`) {
		t.Fatalf("edit task: %d %s", code, body)
	}
	// List with filters and paging: two tasks, one per page.
	code, body = todoCall(m, "GET", "/api/todos/groups/"+gid+"/tasks?limit=1", "")
	if code != 200 || !strings.Contains(body, `"total":2`) || !strings.Contains(body, `"more":true`) {
		t.Fatalf("list tasks paging: %d %s", code, body)
	}
	code, body = todoCall(m, "GET", "/api/todos/groups/"+gid+"/tasks?limit=20&status=completed", "")
	if code != 200 || !strings.Contains(body, `"total":1`) || strings.Contains(body, `"more":true`) {
		t.Fatalf("list tasks filter: %d %s", code, body)
	}
	// Reorder, archive and restore.
	for _, step := range []struct{ method, path, body string }{
		{"POST", "/api/todos/tasks/" + tid2 + "/move", `{"direction":"up"}`},
		{"POST", "/api/todos/tasks/" + tid2 + "/archive", ""},
		{"POST", "/api/todos/tasks/" + tid2 + "/restore", ""},
		{"POST", "/api/todos/groups/" + gid + "/archive", ""},
		{"POST", "/api/todos/groups/" + gid + "/restore", ""},
	} {
		if code, body = todoCall(m, step.method, step.path, step.body); code != 200 {
			t.Fatalf("%s %s: %d %s", step.method, step.path, code, body)
		}
	}
	// A single-group list has no neighbour to swap with: the move fails cleanly.
	if code, _ = todoCall(m, "POST", "/api/todos/groups/"+gid+"/move", `{"direction":"down"}`); code != 400 {
		t.Fatalf("boundary move: %d", code)
	}
	// An archived task is hidden from the default list.
	todoCall(m, "POST", "/api/todos/tasks/"+tid2+"/archive", "")
	if code, body = todoCall(m, "GET", "/api/todos/groups/"+gid+"/tasks?limit=20", ""); code != 200 || !strings.Contains(body, `"total":1`) {
		t.Fatalf("archived task must be hidden: %d %s", code, body)
	}
}

// TestTodosRefusals checks bad input, bad ids and unknown fields.
func TestTodosRefusals(t *testing.T) {
	_, m := todosServer(t)
	gid := func() string {
		code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"G"}`)
		if code != 201 {
			t.Fatalf("setup group: %d %s", code, body)
		}
		return idOf(t, body)
	}()
	cases := []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/todos/groups", `{"name":""}`, 400},
		{"POST", "/api/todos/groups", `{"name":"x","bogus":1}`, 400},
		{"POST", "/api/todos/groups", `{"name":1}`, 400},
		{"GET", "/api/todos/groups/xyz", "", 404},
		{"GET", "/api/todos/groups/" + strings.Repeat("a", 32), "", 404},
		{"GET", "/api/todos/groups?limit=99", "", 400},
		{"GET", "/api/todos/groups?offset=-1", "", 400},
		{"GET", "/api/todos/groups?archived=nope", "", 400},
		{"POST", "/api/todos/groups/" + gid + "/tasks", `{"title":"x","due_local":"2026-03-29T02:30","due_zone":"Europe/Berlin"}`, 400}, // gap
		{"POST", "/api/todos/groups/" + gid + "/tasks", `{"title":"x","due_local":"2026-10-25T02:30","due_zone":"Europe/Berlin"}`, 400}, // ambiguous without fold
		{"POST", "/api/todos/groups/" + gid + "/tasks", `{"title":"x","due_local":"2026-10-25T02:30","due_zone":"Europe/Berlin","fold":"first"}`, 201},
		{"PUT", "/api/todos/tasks/" + strings.Repeat("c", 32), `{"status":"nope"}`, 404}, // unknown id
	}
	for _, c := range cases {
		if code, _ := todoCall(m, c.method, c.path, c.body); code != c.want {
			t.Fatalf("%s %s %s: got %d, want %d", c.method, c.path, c.body, code, c.want)
		}
	}
	// Without a wired service the endpoints say so.
	s2 := &Server{d: Deps{}}
	m2 := http.NewServeMux()
	s2.todosRoutes(m2)
	if code, _ := todoCall(m2, "GET", "/api/todos/groups", ""); code != 404 {
		t.Fatalf("no service: %d", code)
	}
}

// TestTodosNewFields walks move-to-group, archive-via-edit, recurrence,
// reminders, prereq counts and the owner/priority filters through the API.
func TestTodosNewFields(t *testing.T) {
	_, m := todosServer(t)
	mk := func(name string) string {
		code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"`+name+`"}`)
		if code != 201 {
			t.Fatalf("group %s: %d %s", name, code, body)
		}
		return idOf(t, body)
	}
	g1, g2 := mk("One"), mk("Two")

	// Create with recurrence and a reminder offset; the group in the body is refused.
	if code, _ := todoCall(m, "POST", "/api/todos/groups/"+g1+"/tasks",
		`{"title":"Standup","recurrence":"daily","remind_before":30,"due_at":"2026-12-24T09:00:00Z","group_id":"`+g2+`"}`); code != 400 {
		t.Fatalf("group_id in a create body must be refused: %d", code)
	}
	code, body := todoCall(m, "POST", "/api/todos/groups/"+g1+"/tasks",
		`{"title":"Standup","recurrence":"daily","remind_before":30,"due_at":"2026-12-24T09:00:00Z","due_zone":"UTC"}`)
	if code != 201 || !strings.Contains(body, `"recurrence":"daily"`) || !strings.Contains(body, `"remind_before":30`) {
		t.Fatalf("create with recurrence/reminder: %d %s", code, body)
	}
	tid := idOf(t, body)
	code, body = todoCall(m, "POST", "/api/todos/groups/"+g1+"/tasks", `{"title":"Prep"}`)
	tid2 := idOf(t, body)
	code, body = todoCall(m, "POST", "/api/todos/groups/"+g2+"/tasks", `{"title":"Other"}`)
	tid3 := idOf(t, body)
	// Give the first task a prereq so the readout shows 0 of 1 done.
	if code, _ = todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"prereqs":["`+tid2+`"]}`); code != 200 {
		t.Fatalf("set prereq: %d", code)
	}
	code, body = todoCall(m, "GET", "/api/todos/tasks/"+tid, "")
	if code != 200 || !strings.Contains(body, `"prereqs":["`+tid2+`"]`) || !strings.Contains(body, `"prereqs_done":0`) {
		t.Fatalf("prereq readout: %d %s", code, body)
	}

	// Move the task to the other group via PUT; prereqs are cleared.
	code, body = todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"group_id":"`+g2+`"}`)
	if code != 200 || !strings.Contains(body, `"group_id":"`+g2+`"`) || strings.Contains(body, `"prereqs"`) {
		t.Fatalf("move to group: %d %s", code, body)
	}
	code, body = todoCall(m, "GET", "/api/todos/groups/"+g1+"/tasks?limit=20", "")
	if !strings.Contains(body, `"total":1`) {
		t.Fatalf("source group after move: %s", body)
	}
	// Moving into an unknown or the same... unknown group is a 404; a bogus id a 400.
	if code, _ := todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"group_id":"`+strings.Repeat("e", 32)+`"}`); code != 404 {
		t.Fatalf("unknown target group: %d", code)
	}
	if code, _ := todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"group_id":"zz"}`); code != 400 {
		t.Fatalf("bad target group id: %d", code)
	}

	// Archive and restore through the edit, so editing un-archives.
	if code, _ := todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"archived":true}`); code != 200 {
		t.Fatalf("archive via edit: %d", code)
	}
	code, body = todoCall(m, "GET", "/api/todos/groups/"+g2+"/tasks?limit=20", "")
	if strings.Contains(body, `"title":"Standup"`) {
		t.Fatalf("archived via edit must hide: %s", body)
	}
	code, body = todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"archived":false}`)
	if code != 200 || !strings.Contains(body, `"archived":false`) {
		t.Fatalf("restore via edit: %d %s", code, body)
	}
	// The group loop: archive and restore through PUT.
	if code, _ := todoCall(m, "PUT", "/api/todos/groups/"+g2, `{"archived":true}`); code != 200 {
		t.Fatalf("group archive via edit: %d", code)
	}
	if code, _ := todoCall(m, "PUT", "/api/todos/groups/"+g2, `{"archived":false}`); code != 200 {
		t.Fatalf("group restore via edit: %d", code)
	}

	// Owner and priority filters on task lists; rejected on group lists.
	code, body = todoCall(m, "GET", "/api/todos/groups/"+g1+"/tasks?limit=20&priority=high", "")
	if code != 200 || !strings.Contains(body, `"total":0`) {
		t.Fatalf("priority filter: %d %s", code, body)
	}
	if code, _ := todoCall(m, "GET", "/api/todos/groups/"+g1+"/tasks?limit=20&priority=urgent", ""); code != 400 {
		t.Fatalf("bad priority: %d", code)
	}
	if code, _ := todoCall(m, "GET", "/api/todos/groups?owner=x", ""); code != 400 {
		t.Fatalf("owner on a group list: %d", code)
	}
	if code, body := todoCall(m, "POST", "/api/todos/groups/"+g1+"/tasks", `{"title":"Owned","owner":"Ann"}`); code != 201 {
		t.Fatalf("owned task: %d %s", code, body)
	}
	code, body = todoCall(m, "GET", "/api/todos/groups/"+g1+"/tasks?limit=20&owner=ANN", "")
	if code != 200 || !strings.Contains(body, `"total":1`) {
		t.Fatalf("owner filter is ASCII case-insensitive: %d %s", code, body)
	}

	// Completing the recurring task spawns the next occurrence.
	if code, _ := todoCall(m, "PUT", "/api/todos/tasks/"+tid, `{"status":"completed"}`); code != 200 {
		t.Fatalf("complete recurring: %d", code)
	}
	code, body = todoCall(m, "GET", "/api/todos/groups/"+g2+"/tasks?limit=20&status=open", "")
	if code != 200 || !strings.Contains(body, `"total":2`) || !strings.Contains(body, `"recurrence":"daily"`) {
		t.Fatalf("next occurrence spawned: %d %s", code, body)
	}
	_ = tid3
}

// TestTodosBulk covers the bulk endpoint: per-id results, action validation
// and the id cap.
func TestTodosBulk(t *testing.T) {
	_, m := todosServer(t)
	code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"G"}`)
	gid := idOf(t, body)
	code, body = todoCall(m, "POST", "/api/todos/groups", `{"name":"H"}`)
	gid2 := idOf(t, body)
	ids := make([]string, 0, 3)
	for _, title := range []string{"a", "b", "c"} {
		code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"`+title+`"}`)
		if code != 201 {
			t.Fatalf("setup task: %d %s", code, body)
		}
		ids = append(ids, idOf(t, body))
	}
	// Archive two, one id unknown: the reply counts done and failed.
	code, body = todoCall(m, "POST", "/api/todos/tasks/bulk",
		`{"action":"archive","ids":["`+ids[0]+`","`+ids[1]+`","`+strings.Repeat("f", 32)+`"]}`)
	if code != 200 || !strings.Contains(body, `"done":2`) || !strings.Contains(body, `"failed":[{"id":"`+strings.Repeat("f", 32)+`"`) {
		t.Fatalf("bulk archive: %d %s", code, body)
	}
	// Restore them, move one to the other group, set one completed.
	if code, body := todoCall(m, "POST", "/api/todos/tasks/bulk", `{"action":"restore","ids":["`+ids[0]+`","`+ids[1]+`"]}`); code != 200 || !strings.Contains(body, `"done":2`) {
		t.Fatalf("bulk restore: %d %s", code, body)
	}
	if code, body := todoCall(m, "POST", "/api/todos/tasks/bulk", `{"action":"move_group","ids":["`+ids[0]+`"],"group_id":"`+gid2+`"}`); code != 200 || !strings.Contains(body, `"done":1`) {
		t.Fatalf("bulk move_group: %d %s", code, body)
	}
	if code, body := todoCall(m, "POST", "/api/todos/tasks/bulk", `{"action":"status","ids":["`+ids[1]+`"],"status":"completed"}`); code != 200 || !strings.Contains(body, `"done":1`) {
		t.Fatalf("bulk status: %d %s", code, body)
	}
	// A reminder without a due time is refused with a corrective message.
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"x","remind_before":30}`)
	if code != 400 || !strings.Contains(body, "a reminder needs a due time") {
		t.Fatalf("reminder without due: %d %s", code, body)
	}
	// Refusals.
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"action":"delete","ids":["` + ids[2] + `"]}`, 400},
		{`{"action":"archive"}`, 400},
		{`{"action":"archive","ids":[]}`, 400},
		{`{"action":"move_group","ids":["` + ids[2] + `"]}`, 400},
		{`{"action":"status","ids":["` + ids[2] + `"],"status":"nope"}`, 400},
		{`{"action":"archive","ids":["` + strings.Repeat("a", 32) + `"],"bogus":1}`, 400},
	} {
		if code, _ := todoCall(m, "POST", "/api/todos/tasks/bulk", c.body); code != c.want {
			t.Fatalf("bulk %s: got %d, want %d", c.body, code, c.want)
		}
	}
	// More than 50 ids is refused.
	many := make([]string, 51)
	for i := range many {
		many[i] = strings.Repeat("a", 32)
	}
	b, _ := json.Marshal(map[string]any{"action": "archive", "ids": many})
	if code, _ := todoCall(m, "POST", "/api/todos/tasks/bulk", string(b)); code != 400 {
		t.Fatalf("bulk id cap: %d", code)
	}
}

// TestTodosBulkErrorText checks the per-id failure messages of the bulk
// endpoint: known problems keep their corrective text, an unknown id says so,
// and an internal storage failure never leaks its raw error text.
func TestTodosBulkErrorText(t *testing.T) {
	_, m, db := todosServerDB(t)
	code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"G"}`)
	gid := idOf(t, body)
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"a"}`)
	if code != 201 {
		t.Fatalf("setup task: %d %s", code, body)
	}
	tid := idOf(t, body)
	unknown := strings.Repeat("f", 32)

	// One good id, one unknown id, one malformed id: each failure says what
	// happened without internal details.
	code, body = todoCall(m, "POST", "/api/todos/tasks/bulk",
		`{"action":"archive","ids":["`+tid+`","`+unknown+`","xyz"]}`)
	if code != 200 || !strings.Contains(body, `"done":1`) {
		t.Fatalf("bulk archive: %d %s", code, body)
	}
	var reply struct {
		Failed []struct {
			ID    string `json:"id"`
			Error string `json:"error"`
		} `json:"failed"`
	}
	if err := json.Unmarshal([]byte(body), &reply); err != nil || len(reply.Failed) != 2 {
		t.Fatalf("failed list: %s", body)
	}
	if reply.Failed[0].ID != unknown || reply.Failed[0].Error != "no such task" {
		t.Fatalf("unknown id message: %+v", reply.Failed[0])
	}
	if reply.Failed[1].ID != "xyz" || !strings.Contains(reply.Failed[1].Error, "invalid") {
		t.Fatalf("invalid id keeps its corrective message: %+v", reply.Failed[1])
	}

	// With storage broken, the failure text is fixed and carries no raw
	// storage error.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	code, body = todoCall(m, "POST", "/api/todos/tasks/bulk", `{"action":"archive","ids":["`+tid+`"]}`)
	if code != 200 || !strings.Contains(body, `"done":0`) {
		t.Fatalf("bulk with broken storage: %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &reply); err != nil || len(reply.Failed) != 1 {
		t.Fatalf("failed list: %s", body)
	}
	if reply.Failed[0].Error != "the to-do list could not complete that" {
		t.Fatalf("internal error leaked: %q", reply.Failed[0].Error)
	}
	if strings.Contains(reply.Failed[0].Error, "sql") || strings.Contains(reply.Failed[0].Error, "database") {
		t.Fatalf("raw storage error leaked: %q", reply.Failed[0].Error)
	}
}

// TestTodosErrorMapping checks corrective errors reach the client and map to
// the documented status codes (not 500s).
func TestTodosErrorMapping(t *testing.T) {
	_, m := todosServer(t)
	code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"G"}`)
	if code != 201 {
		t.Fatalf("setup: %d %s", code, body)
	}
	gid := idOf(t, body)
	// A malformed updated_at is invalid input, not a server fault.
	if code, _ = todoCall(m, "PUT", "/api/todos/groups/"+gid, `{"name":"X","updated_at":"bogus"}`); code != 400 {
		t.Fatalf("malformed updated_at: %d, want 400", code)
	}
	// The corrective due-time messages reach the client.
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"x","due_local":"2026-10-25T02:30","due_zone":"Europe/Berlin"}`)
	if code != 400 || !strings.Contains(body, "happens twice") {
		t.Fatalf("ambiguous due must explain itself: %d %s", code, body)
	}
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"x","due_local":"2026-03-29T02:30","due_zone":"Europe/Berlin"}`)
	if code != 400 || !strings.Contains(body, "does not exist") {
		t.Fatalf("gap due must explain itself: %d %s", code, body)
	}
	// A zone without a due time is refused on create, as on edit.
	if code, _ = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"x","due_zone":"Europe/Berlin"}`); code != 400 {
		t.Fatalf("zone without due on create: %d, want 400", code)
	}
}

// TestTodosDelete checks the permanent delete endpoints: a task and a group
// with its tasks go away with 204, unknown and malformed ids are 404, and the
// service refuses when it is not wired in.
func TestTodosDelete(t *testing.T) {
	_, m := todosServer(t)
	code, body := todoCall(m, "POST", "/api/todos/groups", `{"name":"Trip"}`)
	if code != 201 {
		t.Fatalf("setup group: %d %s", code, body)
	}
	gid := idOf(t, body)
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"Book flight"}`)
	if code != 201 {
		t.Fatalf("setup task: %d %s", code, body)
	}
	tid := idOf(t, body)

	// Deleting the task: 204, then 404 on read and on a second delete.
	if code, _ = todoCall(m, "DELETE", "/api/todos/tasks/"+tid, ""); code != 204 {
		t.Fatalf("delete task: %d, want 204", code)
	}
	if code, _ = todoCall(m, "GET", "/api/todos/tasks/"+tid, ""); code != 404 {
		t.Fatalf("deleted task read: %d, want 404", code)
	}
	if code, _ = todoCall(m, "DELETE", "/api/todos/tasks/"+tid, ""); code != 404 {
		t.Fatalf("second task delete: %d, want 404", code)
	}

	// Deleting the group takes its remaining tasks with it.
	code, body = todoCall(m, "POST", "/api/todos/groups/"+gid+"/tasks", `{"title":"Visa"}`)
	if code != 201 {
		t.Fatalf("setup second task: %d %s", code, body)
	}
	tid2 := idOf(t, body)
	if code, _ = todoCall(m, "DELETE", "/api/todos/groups/"+gid, ""); code != 204 {
		t.Fatalf("delete group: %d, want 204", code)
	}
	if code, _ = todoCall(m, "GET", "/api/todos/groups/"+gid, ""); code != 404 {
		t.Fatalf("deleted group read: %d, want 404", code)
	}
	if code, _ = todoCall(m, "GET", "/api/todos/tasks/"+tid2, ""); code != 404 {
		t.Fatalf("task of deleted group read: %d, want 404", code)
	}
	if code, body = todoCall(m, "GET", "/api/todos/groups?limit=20", ""); code != 200 || !strings.Contains(body, `"total":0`) {
		t.Fatalf("list after delete: %d %s", code, body)
	}

	// Malformed and unknown ids are 404, never 500.
	for _, path := range []string{"/api/todos/groups/short", "/api/todos/groups/ffffffffffffffffffffffffffffffff", "/api/todos/tasks/short", "/api/todos/tasks/ffffffffffffffffffffffffffffffff"} {
		if code, _ = todoCall(m, "DELETE", path, ""); code != 404 {
			t.Fatalf("delete %s: %d, want 404", path, code)
		}
	}

	// Without a To-dos service the routes refuse cleanly.
	var bare Server
	bm := http.NewServeMux()
	bare.todosRoutes(bm)
	if code, _ = todoCall(bm, "DELETE", "/api/todos/groups/ffffffffffffffffffffffffffffffff", ""); code != 404 {
		t.Fatalf("delete without service: %d, want 404", code)
	}
}
