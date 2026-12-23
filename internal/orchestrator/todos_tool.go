// This file runs the chat agent's eight To-dos tools (see docs/todos.md). To-dos
// are personal plans, not workers or timers, and a status is not proof that
// external work happened. Only the chat orchestrator has these tools; workers
// never see To-dos. Writes are direct and marked mutating. Delete means archive,
// which is always reversible, and happens only when the user asked for removal.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"falco/internal/todos"
)

// cardFailure handles a card build that failed: the detailed error goes to the
// server log only, and the model sees a fixed note, so backend detail (storage
// errors and the like) never enters the tool result.
func cardFailure(kind string, err error) string {
	log.Printf("todos: %s card failed: %v", kind, err)
	return "the " + kind + " card could not be made"
}

// todosFeedback marks a To-dos tool error the model can fix: a validation,
// unknown-id, conflict or cap failure. All To-dos writes are single
// transactions, so such a failure changed nothing and is reported back instead
// of ending the run.
type todosFeedback struct{ err error }

func (e todosFeedback) Error() string { return e.err.Error() }
func (e todosFeedback) Unwrap() error { return e.err }

// todoGroupView is how the agent sees one group.
type todoGroupView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Archived    bool   `json:"archived"`
	SortOrder   int    `json:"sort_order"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// todoTaskView is how the agent sees one task.
type todoTaskView struct {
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

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func groupView(g todos.Group) todoGroupView {
	return todoGroupView{ID: g.ID, Name: g.Name, Description: g.Description, Archived: g.Archived,
		SortOrder: g.SortOrder, CreatedAt: fmtTime(g.CreatedAt), UpdatedAt: fmtTime(g.UpdatedAt)}
}

func (l *Loop) taskView(t todos.Task) todoTaskView {
	v := todoTaskView{ID: t.ID, GroupID: t.GroupID, Title: t.Title, Description: t.Description, Owner: t.Owner,
		Status: t.Status, Priority: t.Priority, DueAt: fmtTime(t.DueAt), DueZone: t.DueZone,
		Recurrence: t.Recurrence, RemindBefore: t.RemindBefore, Overdue: t.Overdue(time.Now()),
		Archived: t.Archived, SortOrder: t.SortOrder, Prereqs: t.Prereqs, PrereqsDone: t.PrereqsDone,
		CompletedAt: fmtTime(t.CompletedAt), CancelledAt: fmtTime(t.CancelledAt),
		CreatedAt: fmtTime(t.CreatedAt), UpdatedAt: fmtTime(t.UpdatedAt)}
	return v
}

// listQueryOf builds a todos.ListQuery from the shared list arguments. The
// tool schemas make limit required, so a zero or out-of-range limit is an
// error here, not a default.
func listQueryOf(query, archived, status, owner, priority string, limit, offset int) (todos.ListQuery, error) {
	if limit < 1 || limit > todos.MaxLimit || offset < 0 || offset > todos.MaxOffset {
		return todos.ListQuery{}, fmt.Errorf("%w: limit must be 1..%d and offset 0..%d", todos.ErrInvalid, todos.MaxLimit, todos.MaxOffset)
	}
	q := todos.ListQuery{Query: query, Limit: limit, Offset: offset, Status: status, Owner: owner, Priority: priority}
	switch archived {
	case "":
		q.Archived = todos.ActiveOnly
	case "active", "archived", "all":
		q.Archived = todos.ArchivedFilter(archived)
	default:
		return q, fmt.Errorf("%w: archived must be active, archived or all", todos.ErrInvalid)
	}
	return q, nil
}

// parseDue parses an RFC3339 due instant with offset; an empty string clears it.
func parseDue(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: due_at must be RFC3339 with a UTC offset", todos.ErrInvalid)
	}
	return t, nil
}

// todosTool carries out one of the eight To-dos operations. It returns the value
// for the model, whether the call changed anything, and an error whose text tells
// the model what to fix.
func (l *Loop) todosTool(ctx context.Context, conversationID, name string, raw []byte) (any, bool, error) {
	// Validate the arguments against the published schema first, so malformed
	// calls are reported as such even when To-dos are not configured.
	tool := findTool(name)
	if tool == nil {
		return nil, false, errors.New("unauthorized internal operation")
	}
	var generic map[string]json.RawMessage
	if err := decodeArgsSchema(tool.InputSchema, raw, &generic); err != nil {
		return nil, false, err
	}
	if l.todos == nil {
		return nil, false, errors.New("To-dos are not available")
	}
	if conversationID == "" {
		return nil, false, errors.New("To-dos need a conversation")
	}
	switch name {
	case "list_groups":
		var a struct {
			Query    string `json:"query"`
			Archived string `json:"archived"`
			Limit    int    `json:"limit"`
			Offset   int    `json:"offset"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		q, err := listQueryOf(a.Query, a.Archived, "", "", "", a.Limit, a.Offset)
		if err != nil {
			return nil, false, err
		}
		list, err := l.todos.ListGroups(ctx, q)
		if err != nil {
			return nil, false, err
		}
		out := struct {
			Groups     []todoGroupView `json:"groups"`
			Total      int             `json:"total"`
			More       bool            `json:"more"`
			NextOffset int             `json:"next_offset,omitempty"`
		}{Groups: []todoGroupView{}, Total: list.Total, More: list.More, NextOffset: list.NextOffset}
		for _, g := range list.Groups {
			out.Groups = append(out.Groups, groupView(g))
		}
		return out, false, nil
	case "add_group":
		var a struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		g, err := l.todos.CreateGroup(ctx, a.Name, a.Description)
		if err != nil {
			return nil, false, err
		}
		out := struct {
			Group    todoGroupView `json:"group"`
			Card     string        `json:"card,omitempty"`
			CardNote string        `json:"card_note,omitempty"`
		}{Group: groupView(g)}
		marker, cerr := l.todos.GroupCard(ctx, conversationID, g.ID)
		if cerr != nil {
			out.CardNote = cardFailure("group", cerr)
		} else {
			out.Card = marker
		}
		return out, true, nil
	case "edit_group":
		var a struct {
			GroupID     string `json:"group_id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Archived    bool   `json:"archived"`
			HasArchived bool   `json:"-"`
			UpdatedAt   string `json:"updated_at"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		// decodeArgs rejects nulls, so presence flags come from the raw fields.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, false, err
		}
		patch := todos.GroupPatch{}
		if f, ok := fields["name"]; ok {
			if err := json.Unmarshal(f, &a.Name); err != nil {
				return nil, false, err
			}
			patch.Name = &a.Name
		}
		if f, ok := fields["description"]; ok {
			if err := json.Unmarshal(f, &a.Description); err != nil {
				return nil, false, err
			}
			patch.Description = &a.Description
		}
		if f, ok := fields["archived"]; ok {
			if err := json.Unmarshal(f, &a.Archived); err != nil {
				return nil, false, err
			}
			patch.Archived = &a.Archived
		}
		if a.UpdatedAt != "" {
			t, err := time.Parse(time.RFC3339Nano, a.UpdatedAt)
			if err != nil {
				return nil, false, fmt.Errorf("%w: updated_at must be RFC3339", todos.ErrInvalid)
			}
			patch.ExpectedUpdatedAt = t
		}
		g, err := l.todos.UpdateGroup(ctx, a.GroupID, patch)
		if err != nil {
			return nil, false, err
		}
		return struct {
			Group todoGroupView `json:"group"`
		}{Group: groupView(g)}, true, nil
	case "delete_group":
		var a struct {
			GroupID string `json:"group_id"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if _, err := l.todos.ArchiveGroup(ctx, a.GroupID); err != nil {
			return nil, false, err
		}
		return struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}{ID: a.GroupID, Note: "archived: its tasks are hidden and everything can be restored; nothing was permanently deleted"}, true, nil
	case "list_tasks":
		var a struct {
			GroupID  string `json:"group_id"`
			TaskID   string `json:"task_id"`
			Query    string `json:"query"`
			Status   string `json:"status"`
			Owner    string `json:"owner"`
			Priority string `json:"priority"`
			Archived string `json:"archived"`
			Limit    int    `json:"limit"`
			Offset   int    `json:"offset"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if a.TaskID != "" {
			t, err := l.todos.GetTask(ctx, a.TaskID)
			if err != nil {
				return nil, false, err
			}
			out := struct {
				Task     todoTaskView `json:"task"`
				Card     string       `json:"card,omitempty"`
				CardNote string       `json:"card_note,omitempty"`
			}{Task: l.taskView(t)}
			marker, cerr := l.todos.TaskCard(ctx, conversationID, t.ID)
			if cerr != nil {
				out.CardNote = cardFailure("task", cerr)
			} else {
				out.Card = marker
			}
			return out, false, nil
		}
		q, err := listQueryOf(a.Query, a.Archived, a.Status, a.Owner, a.Priority, a.Limit, a.Offset)
		if err != nil {
			return nil, false, err
		}
		list, err := l.todos.ListTasks(ctx, a.GroupID, q)
		if err != nil {
			return nil, false, err
		}
		out := struct {
			GroupID    string         `json:"group_id"`
			Tasks      []todoTaskView `json:"tasks"`
			Total      int            `json:"total"`
			More       bool           `json:"more"`
			NextOffset int            `json:"next_offset,omitempty"`
		}{GroupID: a.GroupID, Tasks: []todoTaskView{}, Total: list.Total, More: list.More, NextOffset: list.NextOffset}
		for _, t := range list.Tasks {
			out.Tasks = append(out.Tasks, l.taskView(t))
		}
		return out, false, nil
	case "add_task":
		var a struct {
			GroupID      string   `json:"group_id"`
			Title        string   `json:"title"`
			Description  string   `json:"description"`
			Owner        string   `json:"owner"`
			Priority     string   `json:"priority"`
			DueAt        string   `json:"due_at"`
			DueZone      string   `json:"due_zone"`
			Recurrence   string   `json:"recurrence"`
			RemindBefore int      `json:"remind_before"`
			Prereqs      []string `json:"prereqs"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		due, err := parseDue(a.DueAt)
		if err != nil {
			return nil, false, err
		}
		t, err := l.todos.CreateTask(ctx, todos.TaskInput{GroupID: a.GroupID, Title: a.Title, Description: a.Description,
			Owner: a.Owner, Priority: a.Priority, DueAt: due, DueZone: a.DueZone, Recurrence: a.Recurrence,
			RemindBefore: a.RemindBefore, Prereqs: a.Prereqs})
		if err != nil {
			return nil, false, err
		}
		out := struct {
			Task     todoTaskView `json:"task"`
			Card     string       `json:"card,omitempty"`
			CardNote string       `json:"card_note,omitempty"`
		}{Task: l.taskView(t)}
		marker, cerr := l.todos.TaskCard(ctx, conversationID, t.ID)
		if cerr != nil {
			out.CardNote = cardFailure("task", cerr)
		} else {
			out.Card = marker
		}
		return out, true, nil
	case "edit_task":
		var a struct {
			TaskID       string   `json:"task_id"`
			Title        string   `json:"title"`
			Description  string   `json:"description"`
			Owner        string   `json:"owner"`
			Status       string   `json:"status"`
			Priority     string   `json:"priority"`
			DueAt        string   `json:"due_at"`
			DueZone      string   `json:"due_zone"`
			Recurrence   string   `json:"recurrence"`
			RemindBefore int      `json:"remind_before"`
			GroupID      string   `json:"group_id"`
			Archived     bool     `json:"archived"`
			Prereqs      []string `json:"prereqs"`
			UpdatedAt    string   `json:"updated_at"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, false, err
		}
		patch := todos.TaskPatch{}
		strField := func(key string, dst *string) error {
			f, ok := fields[key]
			if !ok {
				return nil
			}
			if err := json.Unmarshal(f, dst); err != nil {
				return err
			}
			return nil
		}
		if err := strField("title", &a.Title); err != nil {
			return nil, false, err
		}
		if _, ok := fields["title"]; ok {
			patch.Title = &a.Title
		}
		if err := strField("description", &a.Description); err != nil {
			return nil, false, err
		}
		if _, ok := fields["description"]; ok {
			patch.Description = &a.Description
		}
		if err := strField("owner", &a.Owner); err != nil {
			return nil, false, err
		}
		if _, ok := fields["owner"]; ok {
			patch.Owner = &a.Owner
		}
		if err := strField("status", &a.Status); err != nil {
			return nil, false, err
		}
		if _, ok := fields["status"]; ok {
			patch.Status = &a.Status
		}
		if err := strField("priority", &a.Priority); err != nil {
			return nil, false, err
		}
		if _, ok := fields["priority"]; ok {
			patch.Priority = &a.Priority
		}
		if f, ok := fields["due_at"]; ok {
			if err := json.Unmarshal(f, &a.DueAt); err != nil {
				return nil, false, err
			}
			due, err := parseDue(a.DueAt)
			if err != nil {
				return nil, false, err
			}
			patch.DueAt = &due
		}
		if err := strField("due_zone", &a.DueZone); err != nil {
			return nil, false, err
		}
		if _, ok := fields["due_zone"]; ok {
			patch.DueZone = &a.DueZone
		}
		if f, ok := fields["recurrence"]; ok {
			if err := json.Unmarshal(f, &a.Recurrence); err != nil {
				return nil, false, err
			}
			patch.Recurrence = &a.Recurrence
		}
		if f, ok := fields["remind_before"]; ok {
			if err := json.Unmarshal(f, &a.RemindBefore); err != nil {
				return nil, false, err
			}
			patch.RemindBefore = &a.RemindBefore
		}
		if f, ok := fields["group_id"]; ok {
			if err := json.Unmarshal(f, &a.GroupID); err != nil {
				return nil, false, err
			}
			patch.GroupID = &a.GroupID
		}
		if f, ok := fields["archived"]; ok {
			if err := json.Unmarshal(f, &a.Archived); err != nil {
				return nil, false, err
			}
			patch.Archived = &a.Archived
		}
		if f, ok := fields["prereqs"]; ok {
			if err := json.Unmarshal(f, &a.Prereqs); err != nil {
				return nil, false, err
			}
			patch.Prereqs = &a.Prereqs
		}
		if a.UpdatedAt != "" {
			t, err := time.Parse(time.RFC3339Nano, a.UpdatedAt)
			if err != nil {
				return nil, false, fmt.Errorf("%w: updated_at must be RFC3339", todos.ErrInvalid)
			}
			patch.ExpectedUpdatedAt = t
		}
		t, err := l.todos.UpdateTask(ctx, a.TaskID, patch)
		if err != nil {
			return nil, false, err
		}
		out := struct {
			Task     todoTaskView `json:"task"`
			Card     string       `json:"card,omitempty"`
			CardNote string       `json:"card_note,omitempty"`
		}{Task: l.taskView(t)}
		marker, cerr := l.todos.TaskCard(ctx, conversationID, t.ID)
		if cerr != nil {
			out.CardNote = cardFailure("task", cerr)
		} else {
			out.Card = marker
		}
		return out, true, nil
	case "delete_task":
		var a struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if _, err := l.todos.ArchiveTask(ctx, a.TaskID); err != nil {
			return nil, false, err
		}
		return struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}{ID: a.TaskID, Note: "archived: it can be restored (edit_task with archived false); nothing was permanently deleted"}, true, nil
	case "move_task":
		var a struct {
			TaskID    string `json:"task_id"`
			Direction string `json:"direction"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if a.Direction != "up" && a.Direction != "down" {
			return nil, false, fmt.Errorf("%w: direction must be up or down", todos.ErrInvalid)
		}
		if err := l.todos.MoveTask(ctx, a.TaskID, a.Direction == "up"); err != nil {
			return nil, false, err
		}
		return struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}{ID: a.TaskID, Note: "moved " + a.Direction + " within its group"}, true, nil
	case "move_group":
		var a struct {
			GroupID   string `json:"group_id"`
			Direction string `json:"direction"`
		}
		if err := decodeArgs(name, raw, &a); err != nil {
			return nil, false, err
		}
		if a.Direction != "up" && a.Direction != "down" {
			return nil, false, fmt.Errorf("%w: direction must be up or down", todos.ErrInvalid)
		}
		if err := l.todos.MoveGroup(ctx, a.GroupID, a.Direction == "up"); err != nil {
			return nil, false, err
		}
		return struct {
			ID   string `json:"id"`
			Note string `json:"note"`
		}{ID: a.GroupID, Note: "moved " + a.Direction + " in the active group list"}, true, nil
	}
	return nil, false, errors.New("unauthorized internal operation")
}
