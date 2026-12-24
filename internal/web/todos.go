// This file serves the To-dos API and page data: list, create, read, update,
// archive, restore, reorder, move-between-groups and bulk actions for groups
// and tasks. Routes sit behind the existing session, CSRF and origin checks;
// bodies are strict JSON with bounded query parameters. Status codes: 400
// invalid input, 404 unknown ID, 409 stale version or conflict (including
// restore over the active-group cap), 413 body too large, 500 otherwise. See
// docs/todos.md.
package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"falco/internal/todos"
)

// todosRoutes registers the To-dos endpoints.
func (s *Server) todosRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/todos/groups", s.listTodoGroups)
	m.HandleFunc("POST /api/todos/groups", s.addTodoGroup)
	m.HandleFunc("GET /api/todos/groups/{id}", s.getTodoGroup)
	m.HandleFunc("PUT /api/todos/groups/{id}", s.editTodoGroup)
	m.HandleFunc("POST /api/todos/groups/{id}/archive", s.archiveTodoGroup)
	m.HandleFunc("POST /api/todos/groups/{id}/restore", s.restoreTodoGroup)
	m.HandleFunc("DELETE /api/todos/groups/{id}", s.deleteTodoGroup)
	m.HandleFunc("POST /api/todos/groups/{id}/move", s.moveTodoGroup)
	m.HandleFunc("GET /api/todos/groups/{id}/tasks", s.listTodoTasks)
	m.HandleFunc("POST /api/todos/groups/{id}/tasks", s.addTodoTask)
	m.HandleFunc("GET /api/todos/tasks/{id}", s.getTodoTask)
	m.HandleFunc("PUT /api/todos/tasks/{id}", s.editTodoTask)
	m.HandleFunc("POST /api/todos/tasks/{id}/archive", s.archiveTodoTask)
	m.HandleFunc("POST /api/todos/tasks/{id}/restore", s.restoreTodoTask)
	m.HandleFunc("DELETE /api/todos/tasks/{id}", s.deleteTodoTask)
	m.HandleFunc("POST /api/todos/tasks/{id}/move", s.moveTodoTask)
	m.HandleFunc("POST /api/todos/tasks/bulk", s.bulkTodoTasks)
}

// groupJSON is one group as the page shows it.
type groupJSON struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Archived    bool   `json:"archived"`
	SortOrder   int    `json:"sort_order"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// taskJSON is one task as the page shows it. Overdue is derived here, never
// stored; PrereqsDone is the "x of y done" readout for the prerequisite list.
type taskJSON struct {
	ID           string   `json:"id"`
	GroupID      string   `json:"group_id"`
	Title        string   `json:"title"`
	Description  string   `json:"description,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Status       string   `json:"status"`
	Priority     string   `json:"priority"`
	DueAt        string   `json:"due_at,omitempty"`
	DueZone      string   `json:"due_zone,omitempty"`
	Recurrence   string   `json:"recurrence,omitempty"`
	RemindBefore int      `json:"remind_before,omitempty"`
	Overdue      bool     `json:"overdue"`
	Archived     bool     `json:"archived"`
	SortOrder    int      `json:"sort_order"`
	Prereqs      []string `json:"prereqs,omitempty"`
	PrereqsDone  int      `json:"prereqs_done"`
	CompletedAt  string   `json:"completed_at,omitempty"`
	CancelledAt  string   `json:"cancelled_at,omitempty"`
	CreatedAt    string   `json:"created_at"`
	UpdatedAt    string   `json:"updated_at"`
}

func jTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func groupOf(g todos.Group) groupJSON {
	return groupJSON{ID: g.ID, Name: g.Name, Description: g.Description, Archived: g.Archived,
		SortOrder: g.SortOrder, CreatedAt: jTime(g.CreatedAt), UpdatedAt: jTime(g.UpdatedAt)}
}

func taskOf(t todos.Task, now time.Time) taskJSON {
	return taskJSON{ID: t.ID, GroupID: t.GroupID, Title: t.Title, Description: t.Description, Owner: t.Owner,
		Status: t.Status, Priority: t.Priority, DueAt: jTime(t.DueAt), DueZone: t.DueZone, Recurrence: t.Recurrence,
		RemindBefore: t.RemindBefore, Overdue: t.Overdue(now),
		Archived: t.Archived, SortOrder: t.SortOrder, Prereqs: t.Prereqs, PrereqsDone: t.PrereqsDone,
		CompletedAt: jTime(t.CompletedAt), CancelledAt: jTime(t.CancelledAt),
		CreatedAt: jTime(t.CreatedAt), UpdatedAt: jTime(t.UpdatedAt)}
}

// todosReady refuses when no To-dos service is wired in.
func (s *Server) todosReady(w http.ResponseWriter) bool {
	if s.d.Todos == nil {
		s.fail(w, http.StatusNotFound, "To-dos are not available")
		return false
	}
	return true
}

// todosID reads a 32-hex id from the path; anything else is simply unknown.
func (s *Server) todosID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if len(id) != 32 {
		s.fail(w, http.StatusNotFound, "no such to-do")
		return "", false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			s.fail(w, http.StatusNotFound, "no such to-do")
			return "", false
		}
	}
	return id, true
}

// todosFail maps a store error to a reply. ErrInvalid messages are written for
// people, so they are shown; anything else is not.
func (s *Server) todosFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, todos.ErrNotFound):
		s.fail(w, http.StatusNotFound, "no such to-do")
	case errors.Is(err, todos.ErrInvalid):
		s.fail(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, todos.ErrTooMany), errors.Is(err, todos.ErrConflict):
		s.fail(w, http.StatusConflict, err.Error())
	default:
		s.fail(w, http.StatusInternalServerError, "the to-do list could not complete that")
	}
}

// todosListQuery reads the shared list query parameters, bounded. The
// owner/priority filters exist on task lists only; on a group list they are
// rejected, because invalid filters are errors, not ignored.
func (s *Server) todosListQuery(w http.ResponseWriter, r *http.Request, tasks bool) (todos.ListQuery, bool) {
	q := r.URL.Query()
	var out todos.ListQuery
	out.Query = q.Get("q")
	out.Status = q.Get("status")
	if tasks {
		out.Owner = q.Get("owner")
		out.Priority = q.Get("priority")
		switch out.Priority {
		case "", todos.PriorityLow, todos.PriorityNormal, todos.PriorityHigh:
		default:
			s.fail(w, http.StatusBadRequest, "priority must be low, normal or high")
			return out, false
		}
	} else if q.Get("owner") != "" || q.Get("priority") != "" || q.Get("status") != "" {
		s.fail(w, http.StatusBadRequest, "status, owner and priority filters apply to task lists only")
		return out, false
	}
	switch a := q.Get("archived"); a {
	case "", "active", "archived", "all":
		out.Archived = todos.ArchivedFilter(a)
		if a == "" {
			out.Archived = todos.ActiveOnly
		}
	default:
		s.fail(w, http.StatusBadRequest, "archived must be active, archived or all")
		return out, false
	}
	limit := todos.WebPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > todos.MaxLimit {
			s.fail(w, http.StatusBadRequest, "limit must be 1 to 50")
			return out, false
		}
		limit = n
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > todos.MaxOffset {
			s.fail(w, http.StatusBadRequest, "offset must be 0 to 10000")
			return out, false
		}
		offset = n
	}
	out.Limit, out.Offset = limit, offset
	return out, true
}

// listTodoGroups returns one page of groups.
func (s *Server) listTodoGroups(w http.ResponseWriter, r *http.Request) {
	if !s.todosReady(w) {
		return
	}
	q, ok := s.todosListQuery(w, r, false)
	if !ok {
		return
	}
	list, err := s.d.Todos.ListGroups(r.Context(), q)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	out := make([]groupJSON, len(list.Groups))
	for i, g := range list.Groups {
		out[i] = groupOf(g)
	}
	s.json(w, http.StatusOK, map[string]any{"groups": out, "total": list.Total, "more": list.More, "next_offset": list.NextOffset})
}

// groupInput is the body of a group create or edit. Pointers distinguish an
// omitted field (keep) from an empty one (clear); archived toggles the
// reversible archive, so an edit can restore an archived group.
type groupInput struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Archived    *bool   `json:"archived"`
	UpdatedAt   string  `json:"updated_at"`
}

// patch converts an edit body; a nil patch means create.
func (b groupInput) patch() (todos.GroupPatch, error) {
	var p todos.GroupPatch
	if b.Name != nil {
		p.Name = b.Name
	}
	if b.Description != nil {
		p.Description = b.Description
	}
	if b.Archived != nil {
		p.Archived = b.Archived
	}
	if b.UpdatedAt != "" {
		t, err := time.Parse(time.RFC3339Nano, b.UpdatedAt)
		if err != nil {
			return p, fmt.Errorf("%w: updated_at must be RFC3339", todos.ErrInvalid)
		}
		p.ExpectedUpdatedAt = t
	}
	return p, nil
}

// addTodoGroup creates a group.
func (s *Server) addTodoGroup(w http.ResponseWriter, r *http.Request) {
	if !s.todosReady(w) {
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	g, err := s.d.Todos.CreateGroup(r.Context(), body.Name, body.Description)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusCreated, groupOf(g))
}

// getTodoGroup reads one group.
func (s *Server) getTodoGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	g, err := s.d.Todos.GetGroup(r.Context(), id)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, groupOf(g))
}

// editTodoGroup applies a partial update; a stale updated_at is a 409 and keeps
// the entered values in the form.
func (s *Server) editTodoGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	var body groupInput
	if !s.readJSON(w, r, &body) {
		return
	}
	p, err := body.patch()
	if err != nil {
		s.todosFail(w, err)
		return
	}
	g, err := s.d.Todos.UpdateGroup(r.Context(), id, p)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, groupOf(g))
}

// archiveTodoGroup hides a group and its tasks; restore brings it back.
func (s *Server) archiveTodoGroup(w http.ResponseWriter, r *http.Request) {
	s.groupArchiveRestore(w, r, true)
}

func (s *Server) restoreTodoGroup(w http.ResponseWriter, r *http.Request) {
	s.groupArchiveRestore(w, r, false)
}

func (s *Server) groupArchiveRestore(w http.ResponseWriter, r *http.Request, archive bool) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	var g todos.Group
	var err error
	if archive {
		g, err = s.d.Todos.ArchiveGroup(r.Context(), id)
	} else {
		g, err = s.d.Todos.RestoreGroup(r.Context(), id)
	}
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, groupOf(g))
}

// deleteTodoGroup permanently removes a group with all its tasks. Archiving
// stays the reversible option; this is the way out for good.
func (s *Server) deleteTodoGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	if err := s.d.Todos.DeleteGroup(r.Context(), id); err != nil {
		s.todosFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// moveTodo reorders a group or task: body {"direction":"up"|"down"}.
func (s *Server) moveTodo(w http.ResponseWriter, r *http.Request, group bool) {
	if !s.todosReady(w) {
		return
	}
	var body struct {
		Direction string `json:"direction"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if body.Direction != "up" && body.Direction != "down" {
		s.fail(w, http.StatusBadRequest, "direction must be up or down")
		return
	}
	up := body.Direction == "up"
	var err error
	if group {
		id, ok := s.todosID(w, r)
		if !ok {
			return
		}
		err = s.d.Todos.MoveGroup(r.Context(), id, up)
	} else {
		id, ok := s.todosID(w, r)
		if !ok {
			return
		}
		err = s.d.Todos.MoveTask(r.Context(), id, up)
	}
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"ok": true})
}

// moveTodoGroup and moveTodoTask reorder one row within its list.
func (s *Server) moveTodoGroup(w http.ResponseWriter, r *http.Request) { s.moveTodo(w, r, true) }
func (s *Server) moveTodoTask(w http.ResponseWriter, r *http.Request)  { s.moveTodo(w, r, false) }

// listTodoTasks returns one page of one group's tasks.
func (s *Server) listTodoTasks(w http.ResponseWriter, r *http.Request) {
	gid, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	q, ok := s.todosListQuery(w, r, true)
	if !ok {
		return
	}
	list, err := s.d.Todos.ListTasks(r.Context(), gid, q)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	now := time.Now()
	out := make([]taskJSON, len(list.Tasks))
	for i, t := range list.Tasks {
		out[i] = taskOf(t, now)
	}
	s.json(w, http.StatusOK, map[string]any{"group_id": gid, "tasks": out, "total": list.Total, "more": list.More, "next_offset": list.NextOffset})
}

// taskInput is the body of a task create or edit. On create the group comes
// from the path, so a group_id in a create body is refused. On edit, group_id
// moves the task to another group and archived toggles the reversible archive
// (editing can restore an archived task).
type taskInput struct {
	Title        *string   `json:"title"`
	Description  *string   `json:"description"`
	Owner        *string   `json:"owner"`
	Status       *string   `json:"status"`
	Priority     *string   `json:"priority"`
	DueAt        *string   `json:"due_at"` // RFC3339 with offset; "" clears
	DueLocal     string    `json:"due_local"`
	DueZone      *string   `json:"due_zone"`
	Fold         string    `json:"fold"`
	Recurrence   *string   `json:"recurrence"`
	RemindBefore *int      `json:"remind_before"`
	GroupID      *string   `json:"group_id"`
	Archived     *bool     `json:"archived"`
	Prereqs      *[]string `json:"prereqs"`
	UpdatedAt    string    `json:"updated_at"`
}

// resolveDue turns the due fields of a request body into the stored instant and
// zone. A local wall time is resolved in its zone (default UTC); gaps and
// ambiguous times are refused with a corrective message.
func (b taskInput) resolveDue() (due time.Time, zone string, err error) {
	if b.DueAt != nil && b.DueLocal != "" {
		return time.Time{}, "", fmt.Errorf("%w: give due_at or due_local, not both", todos.ErrInvalid)
	}
	zone = "UTC"
	if b.DueZone != nil {
		zone = *b.DueZone
	}
	if b.DueAt != nil {
		if *b.DueAt == "" {
			return time.Time{}, zone, nil
		}
		t, perr := time.Parse(time.RFC3339, *b.DueAt)
		if perr != nil {
			return time.Time{}, "", fmt.Errorf("%w: due_at must be RFC3339 with a UTC offset", todos.ErrInvalid)
		}
		return t, zone, nil
	}
	if b.DueLocal != "" {
		res, rerr := todos.ResolveLocal(b.DueLocal, zone, b.Fold)
		if rerr != nil {
			return time.Time{}, "", rerr
		}
		return res.DueAt, res.TimeZone, nil
	}
	return time.Time{}, zone, nil
}

// toTaskInput converts a create body. The group comes from the path, so a
// group_id in the body is refused rather than silently ignored.
func (b taskInput) toTaskInput(gid string) (todos.TaskInput, error) {
	if b.GroupID != nil {
		return todos.TaskInput{}, fmt.Errorf("%w: the group comes from the path, not the body", todos.ErrInvalid)
	}
	in := todos.TaskInput{GroupID: gid}
	if b.Title != nil {
		in.Title = *b.Title
	}
	if b.Description != nil {
		in.Description = *b.Description
	}
	if b.Owner != nil {
		in.Owner = *b.Owner
	}
	if b.Priority != nil {
		in.Priority = *b.Priority
	}
	if b.Recurrence != nil {
		in.Recurrence = *b.Recurrence
	}
	if b.RemindBefore != nil {
		in.RemindBefore = *b.RemindBefore
	}
	due, zone, err := b.resolveDue()
	if err != nil {
		return in, err
	}
	if due.IsZero() {
		if b.DueZone != nil && *b.DueZone != "" {
			return in, fmt.Errorf("%w: a due zone needs a due time", todos.ErrInvalid)
		}
		zone = ""
	}
	in.DueAt, in.DueZone = due, zone
	if b.Prereqs != nil {
		in.Prereqs = *b.Prereqs
	}
	return in, nil
}

// toPatch converts an edit body.
func (b taskInput) toPatch() (todos.TaskPatch, error) {
	var p todos.TaskPatch
	if b.Title != nil {
		p.Title = b.Title
	}
	if b.Description != nil {
		p.Description = b.Description
	}
	if b.Owner != nil {
		p.Owner = b.Owner
	}
	if b.Status != nil {
		p.Status = b.Status
	}
	if b.Priority != nil {
		p.Priority = b.Priority
	}
	if b.DueAt != nil || b.DueLocal != "" {
		due, zone, err := b.resolveDue()
		if err != nil {
			return p, err
		}
		if due.IsZero() {
			zone = ""
		}
		p.DueAt = &due
		p.DueZone = &zone
	} else if b.DueZone != nil {
		p.DueZone = b.DueZone
	}
	if b.Recurrence != nil {
		p.Recurrence = b.Recurrence
	}
	if b.RemindBefore != nil {
		p.RemindBefore = b.RemindBefore
	}
	if b.GroupID != nil {
		p.GroupID = b.GroupID
	}
	if b.Archived != nil {
		p.Archived = b.Archived
	}
	if b.Prereqs != nil {
		p.Prereqs = b.Prereqs
	}
	if b.UpdatedAt != "" {
		t, err := time.Parse(time.RFC3339Nano, b.UpdatedAt)
		if err != nil {
			return p, fmt.Errorf("%w: updated_at must be RFC3339", todos.ErrInvalid)
		}
		p.ExpectedUpdatedAt = t
	}
	return p, nil
}

// addTodoTask creates a task in a group.
func (s *Server) addTodoTask(w http.ResponseWriter, r *http.Request) {
	gid, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	var body taskInput
	if !s.readJSON(w, r, &body) {
		return
	}
	in, err := body.toTaskInput(gid)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	t, err := s.d.Todos.CreateTask(r.Context(), in)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusCreated, taskOf(t, time.Now()))
}

// getTodoTask reads one task.
func (s *Server) getTodoTask(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	t, err := s.d.Todos.GetTask(r.Context(), id)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, taskOf(t, time.Now()))
}

// editTodoTask applies a partial update; a stale updated_at is a 409.
func (s *Server) editTodoTask(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	var body taskInput
	if !s.readJSON(w, r, &body) {
		return
	}
	p, err := body.toPatch()
	if err != nil {
		s.todosFail(w, err)
		return
	}
	t, err := s.d.Todos.UpdateTask(r.Context(), id, p)
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, taskOf(t, time.Now()))
}

func (s *Server) archiveTodoTask(w http.ResponseWriter, r *http.Request) {
	s.taskArchiveRestore(w, r, true)
}
func (s *Server) restoreTodoTask(w http.ResponseWriter, r *http.Request) {
	s.taskArchiveRestore(w, r, false)
}

func (s *Server) taskArchiveRestore(w http.ResponseWriter, r *http.Request, archive bool) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	var t todos.Task
	var err error
	if archive {
		t, err = s.d.Todos.ArchiveTask(r.Context(), id)
	} else {
		t, err = s.d.Todos.RestoreTask(r.Context(), id)
	}
	if err != nil {
		s.todosFail(w, err)
		return
	}
	s.json(w, http.StatusOK, taskOf(t, time.Now()))
}

// deleteTodoTask permanently removes one task with its prerequisites.
func (s *Server) deleteTodoTask(w http.ResponseWriter, r *http.Request) {
	id, ok := s.todosID(w, r)
	if !ok || !s.todosReady(w) {
		return
	}
	if err := s.d.Todos.DeleteTask(r.Context(), id); err != nil {
		s.todosFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// bulkInput is the body of POST /api/todos/tasks/bulk: one action for a list of
// task ids. move_group needs group_id, status needs a valid status.
type bulkInput struct {
	Action  string   `json:"action"` // archive, restore, move_group, status
	IDs     []string `json:"ids"`
	GroupID string   `json:"group_id"`
	Status  string   `json:"status"`
}

// maxBulkIDs caps one bulk call.
const maxBulkIDs = 50

// bulkTodoTasks applies one action to many tasks. Each id is processed on its
// own, so one bad id does not stop the rest; the reply lists the failures.
func (s *Server) bulkTodoTasks(w http.ResponseWriter, r *http.Request) {
	if !s.todosReady(w) {
		return
	}
	var body bulkInput
	if !s.readJSON(w, r, &body) {
		return
	}
	switch body.Action {
	case "archive", "restore", "move_group", "status":
	default:
		s.fail(w, http.StatusBadRequest, "action must be archive, restore, move_group or status")
		return
	}
	if len(body.IDs) < 1 || len(body.IDs) > maxBulkIDs {
		s.fail(w, http.StatusBadRequest, "ids must hold 1 to 50 task ids")
		return
	}
	if body.Action == "move_group" && body.GroupID == "" {
		s.fail(w, http.StatusBadRequest, "move_group needs group_id")
		return
	}
	if body.Action == "status" {
		switch body.Status {
		case todos.StatusOpen, todos.StatusInProgress, todos.StatusCompleted, todos.StatusCancelled:
		default:
			s.fail(w, http.StatusBadRequest, "status must be open, in_progress, completed or cancelled")
			return
		}
	}
	type failure struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	failed := []failure{}
	done := 0
	for _, id := range body.IDs {
		if err := s.bulkOne(r.Context(), body, id); err != nil {
			// Only messages written for people are shown; anything else is
			// replaced with a fixed text, like the single-task replies.
			var msg string
			switch {
			case errors.Is(err, todos.ErrNotFound):
				msg = "no such task"
			case errors.Is(err, todos.ErrInvalid), errors.Is(err, todos.ErrConflict), errors.Is(err, todos.ErrTooMany):
				msg = err.Error()
			default:
				msg = "the to-do list could not complete that"
			}
			failed = append(failed, failure{ID: id, Error: msg})
			continue
		}
		done++
	}
	s.json(w, http.StatusOK, map[string]any{"done": done, "failed": failed})
}

// bulkOne runs one bulk action on one task id.
func (s *Server) bulkOne(ctx context.Context, body bulkInput, id string) error {
	if len(id) != 32 {
		return fmt.Errorf("%w: id", todos.ErrInvalid)
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("%w: id", todos.ErrInvalid)
		}
	}
	switch body.Action {
	case "archive":
		_, err := s.d.Todos.ArchiveTask(ctx, id)
		return err
	case "restore":
		_, err := s.d.Todos.RestoreTask(ctx, id)
		return err
	case "move_group":
		gid := body.GroupID
		_, err := s.d.Todos.UpdateTask(ctx, id, todos.TaskPatch{GroupID: &gid})
		return err
	case "status":
		st := body.Status
		_, err := s.d.Todos.UpdateTask(ctx, id, todos.TaskPatch{Status: &st})
		return err
	}
	return fmt.Errorf("%w: action", todos.ErrInvalid)
}
