// Tests for the To-dos API: group and task lifecycle, paging and filters,
// stale-version conflicts, archive/restore, due-time resolution, and refusal
// of bad input, bad ids and unknown fields.
package web

import (
	"context"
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
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{d: Deps{Todos: todos.New(db, todos.Options{Content: content.New(db)})}}
	m := http.NewServeMux()
	s.todosRoutes(m)
	return s, m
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
