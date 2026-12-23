// This file holds the task operations of the To-do store: create, read, partial
// update, paged and searched lists, reordering, archive/restore, and the
// prerequisite graph. Prerequisites are informational, same-group and capped;
// cycles, cross-group links and unknown ids are rejected in the same
// transaction as the write, so a rejected write leaves no partial change.
package todos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

const taskCols = `id, group_id, title, description, owner, status, priority, due_at, due_zone, sort_order, archived, completed_at, cancelled_at, created_at, updated_at`

// scanTask reads one task row.
func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var archived int
	var due, completed, cancelled, created, updated string
	err := sc.Scan(&t.ID, &t.GroupID, &t.Title, &t.Description, &t.Owner, &t.Status, &t.Priority,
		&due, &t.DueZone, &t.SortOrder, &archived, &completed, &cancelled, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.Archived = archived == 1
	var err2 error
	if t.DueAt, err2 = parseStamp(due); err2 != nil {
		return t, err2
	}
	if t.CompletedAt, err2 = parseStamp(completed); err2 != nil {
		return t, err2
	}
	if t.CancelledAt, err2 = parseStamp(cancelled); err2 != nil {
		return t, err2
	}
	if t.CreatedAt, err2 = parseStamp(created); err2 != nil {
		return t, err2
	}
	if t.UpdatedAt, err2 = parseStamp(updated); err2 != nil {
		return t, err2
	}
	return t, nil
}

// getTaskTx loads one task inside a transaction.
func getTaskTx(ctx context.Context, tx *sql.Tx, id string) (Task, error) {
	return scanTask(tx.QueryRowContext(ctx, `SELECT `+taskCols+` FROM todo_tasks WHERE id = ?`, id))
}

// prereqsOf loads a task's prerequisite ids, sorted.
func prereqsOf(ctx context.Context, q querier, id string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT depends_on FROM todo_task_deps WHERE task_id = ? ORDER BY depends_on`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return nil, err
		}
		out = append(out, dep)
	}
	return out, rows.Err()
}

// GetTask loads one task with its prerequisites.
func (s *Service) GetTask(ctx context.Context, id string) (Task, error) {
	if err := checkID(id); err != nil {
		return Task{}, err
	}
	t, err := scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM todo_tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if t.Prereqs, err = prereqsOf(ctx, s.db, t.ID); err != nil {
		return Task{}, err
	}
	return t, nil
}

// checkPrereqs validates a prerequisite set for taskID in groupID: every entry
// must be an existing task of the same group, no self-link, no duplicate, at
// most MaxPrereqs, and the whole affected graph must stay acyclic. taskID may
// be empty for a task that does not exist yet (then no cycle is possible).
func checkPrereqs(ctx context.Context, tx *sql.Tx, groupID, taskID string, prereqs []string) error {
	if len(prereqs) > MaxPrereqs {
		return fmt.Errorf("%w: at most %d prerequisites", ErrInvalid, MaxPrereqs)
	}
	seen := make(map[string]bool, len(prereqs))
	for _, p := range prereqs {
		if p == taskID {
			return fmt.Errorf("%w: a task cannot depend on itself", ErrInvalid)
		}
		if seen[p] {
			return fmt.Errorf("%w: duplicate prerequisite", ErrInvalid)
		}
		seen[p] = true
		if err := checkID(p); err != nil {
			return err
		}
		var pg string
		if err := tx.QueryRowContext(ctx, `SELECT group_id FROM todo_tasks WHERE id = ?`, p).Scan(&pg); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: unknown prerequisite", ErrInvalid)
			}
			return err
		}
		if pg != groupID {
			return fmt.Errorf("%w: prerequisites must be in the same group", ErrInvalid)
		}
	}
	// A cycle appears exactly when taskID is reachable from a new prerequisite
	// over depends_on edges. The group's whole graph is loaded once and searched
	// in memory, instead of one query per node while holding the write lock.
	if taskID != "" {
		graph, err := groupDeps(ctx, tx, groupID)
		if err != nil {
			return err
		}
		for _, p := range prereqs {
			if graphReach(graph, p, taskID) {
				return fmt.Errorf("%w: prerequisite cycle", ErrInvalid)
			}
		}
	}
	return nil
}

// groupDeps loads one group's whole prerequisite graph: task id -> its
// prerequisite ids.
func groupDeps(ctx context.Context, tx *sql.Tx, groupID string) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT d.task_id, d.depends_on FROM todo_task_deps d
		JOIN todo_tasks t ON t.id = d.task_id WHERE t.group_id = ?`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	graph := map[string][]string{}
	for rows.Next() {
		var taskID, dep string
		if err := rows.Scan(&taskID, &dep); err != nil {
			return nil, err
		}
		graph[taskID] = append(graph[taskID], dep)
	}
	return graph, rows.Err()
}

// graphReach reports whether target is reachable from start over the graph.
func graphReach(graph map[string][]string, start, target string) bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dep := range graph[cur] {
			if dep == target {
				return true
			}
			if !seen[dep] {
				seen[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	return false
}

// validateTaskFields checks the editable text fields of a task.
func validateTaskFields(title, description, owner, priority, zone string) error {
	if !validRunes(title, MaxTaskTitleRunes) || utf8.RuneCountInString(title) < 1 {
		return fmt.Errorf("%w: title is required and limited to %d code points", ErrInvalid, MaxTaskTitleRunes)
	}
	if !validBytes(description, MaxTaskDescBytes) {
		return fmt.Errorf("%w: description is limited to %d bytes", ErrInvalid, MaxTaskDescBytes)
	}
	if !validRunes(owner, MaxOwnerRunes) {
		return fmt.Errorf("%w: owner label is limited to %d code points", ErrInvalid, MaxOwnerRunes)
	}
	if !validPriority(priority) {
		return fmt.Errorf("%w: priority", ErrInvalid)
	}
	if !validZone(zone) {
		return fmt.Errorf("%w: due zone must be an IANA time zone", ErrInvalid)
	}
	return nil
}

// CreateTask validates and stores a new open task at the end of its group's
// order, with its prerequisites, and indexes it when its group is active.
func (s *Service) CreateTask(ctx context.Context, in TaskInput) (Task, error) {
	if err := checkID(in.GroupID); err != nil {
		return Task{}, err
	}
	priority := in.Priority
	if priority == "" {
		priority = PriorityNormal
	}
	if in.DueZone != "" && in.DueAt.IsZero() {
		return Task{}, fmt.Errorf("%w: a due zone needs a due time", ErrInvalid)
	}
	if err := validateTaskFields(in.Title, in.Description, in.Owner, priority, in.DueZone); err != nil {
		return Task{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	g, err := getGroupTx(ctx, tx, in.GroupID)
	if err != nil {
		return Task{}, err
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM todo_tasks`).Scan(&total); err != nil {
		return Task{}, err
	}
	if total >= s.maxTotalTasks {
		return Task{}, fmt.Errorf("%w: at most %d tasks in total", ErrTooMany, s.maxTotalTasks)
	}
	id, err := newID()
	if err != nil {
		return Task{}, err
	}
	if err := checkPrereqs(ctx, tx, in.GroupID, "", in.Prereqs); err != nil {
		return Task{}, err
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order), 0) + 1 FROM todo_tasks WHERE group_id = ?`, in.GroupID).Scan(&order); err != nil {
		return Task{}, err
	}
	now := stamp(s.now())
	due := ""
	if !in.DueAt.IsZero() {
		due = stamp(in.DueAt)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, description, owner, status, priority, due_at, due_zone, sort_order, archived, completed_at, cancelled_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, 0, '', '', ?, ?)`,
		id, in.GroupID, in.Title, in.Description, in.Owner, priority, due, in.DueZone, order, now, now); err != nil {
		return Task{}, err
	}
	for _, p := range in.Prereqs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES (?, ?)`, id, p); err != nil {
			return Task{}, err
		}
	}
	if !g.Archived {
		if err := s.indexSaveTask(ctx, tx, id, in.Title, in.Description); err != nil {
			return Task{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// UpdateTask applies a partial update. Prerequisites are replaced atomically;
// status transitions maintain completed_at/cancelled_at; a stale
// ExpectedUpdatedAt fails with ErrConflict. Every accepted write bumps
// updated_at.
func (s *Service) UpdateTask(ctx context.Context, id string, p TaskPatch) (Task, error) {
	if err := checkID(id); err != nil {
		return Task{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	t, err := getTaskTx(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	if !p.ExpectedUpdatedAt.IsZero() && !t.UpdatedAt.Equal(p.ExpectedUpdatedAt) {
		return Task{}, fmt.Errorf("%w: stale task version", ErrConflict)
	}
	title, description, owner := t.Title, t.Description, t.Owner
	status, priority, zone := t.Status, t.Priority, t.DueZone
	due := t.DueAt
	if p.Title != nil {
		title = *p.Title
	}
	if p.Description != nil {
		description = *p.Description
	}
	if p.Owner != nil {
		owner = *p.Owner
	}
	if p.Status != nil {
		status = *p.Status
	}
	if p.Priority != nil {
		if *p.Priority == "" {
			// An empty priority is only meaningful on create (the default);
			// on edit it must name one of the three values.
			return Task{}, fmt.Errorf("%w: priority must be low, normal or high", ErrInvalid)
		}
		priority = *p.Priority
	}
	if p.DueAt != nil {
		due = *p.DueAt
	}
	if p.DueZone != nil {
		zone = *p.DueZone
	}
	if zone != "" && due.IsZero() {
		return Task{}, fmt.Errorf("%w: a due zone needs a due time", ErrInvalid)
	}
	if err := validateTaskFields(title, description, owner, priority, zone); err != nil {
		return Task{}, err
	}
	if p.Status != nil && !validStatus(status) {
		return Task{}, fmt.Errorf("%w: status", ErrInvalid)
	}
	now := s.now()
	completed, cancelled := t.CompletedAt, t.CancelledAt
	switch {
	case status == StatusCompleted && t.Status != StatusCompleted:
		completed, cancelled = now, time.Time{}
	case status == StatusCancelled && t.Status != StatusCancelled:
		cancelled, completed = now, time.Time{}
	case status != StatusCompleted && status != StatusCancelled:
		completed, cancelled = time.Time{}, time.Time{}
	}
	if p.Prereqs != nil {
		if err := checkPrereqs(ctx, tx, t.GroupID, id, *p.Prereqs); err != nil {
			return Task{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM todo_task_deps WHERE task_id = ?`, id); err != nil {
			return Task{}, err
		}
		for _, dep := range *p.Prereqs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES (?, ?)`, id, dep); err != nil {
				return Task{}, err
			}
		}
	}
	dueText := ""
	if !due.IsZero() {
		dueText = stamp(due)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET title = ?, description = ?, owner = ?, status = ?, priority = ?, due_at = ?, due_zone = ?, completed_at = ?, cancelled_at = ?, updated_at = ? WHERE id = ?`,
		title, description, owner, status, priority, dueText, zone, stamp2(completed), stamp2(cancelled), stamp(now), id); err != nil {
		return Task{}, err
	}
	// A task is indexed only while its group is active and it is not archived.
	g, err := getGroupTx(ctx, tx, t.GroupID)
	if err != nil {
		return Task{}, err
	}
	if !g.Archived && !t.Archived {
		if err := s.indexSaveTask(ctx, tx, id, title, description); err != nil {
			return Task{}, err
		}
	} else if err := s.indexDeleteTask(ctx, tx, id); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// stamp2 formats a possibly-zero time as the empty string when zero.
func stamp2(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return stamp(t)
}

// ListTasks returns one page of one group's tasks, ordered by sort_order,
// created_at, id, each with its prerequisites.
func (s *Service) ListTasks(ctx context.Context, groupID string, q ListQuery) (TaskList, error) {
	if err := checkID(groupID); err != nil {
		return TaskList{}, err
	}
	if err := q.normalize(); err != nil {
		return TaskList{}, err
	}
	where := `group_id = ? AND ` + archivedWhere("archived", q.Archived)
	args := []any{groupID}
	if q.Status != "" {
		where += ` AND status = ?`
		args = append(args, q.Status)
	}
	if q.Query != "" {
		where += ` AND (title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')`
		pat := likePattern(q.Query)
		args = append(args, pat, pat)
	}
	if _, err := s.GetGroup(ctx, groupID); err != nil {
		return TaskList{}, err
	}
	var out TaskList
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM todo_tasks WHERE `+where, args...).Scan(&out.Total); err != nil {
		return TaskList{}, err
	}
	args = append(args, q.Limit, q.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskCols+` FROM todo_tasks WHERE `+where+
		` ORDER BY sort_order, created_at, id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return TaskList{}, err
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return TaskList{}, err
		}
		out.Tasks = append(out.Tasks, t)
	}
	if err := rows.Err(); err != nil {
		return TaskList{}, err
	}
	// Load prerequisites after the rows are closed: the database has one
	// connection, so a query while rows are open would wait for itself.
	for i := range out.Tasks {
		if out.Tasks[i].Prereqs, err = prereqsOf(ctx, s.db, out.Tasks[i].ID); err != nil {
			return TaskList{}, err
		}
	}
	if q.Offset+len(out.Tasks) < out.Total {
		out.More = true
		out.NextOffset = q.Offset + len(out.Tasks)
	}
	return out, nil
}

// MoveTask swaps a non-archived task with its neighbour in its group's order.
func (s *Service) MoveTask(ctx context.Context, id string, up bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var groupID string
	var order int
	var created string
	if err := tx.QueryRowContext(ctx, `SELECT group_id, sort_order, created_at FROM todo_tasks WHERE id = ? AND archived = 0`, id).Scan(&groupID, &order, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	cmp := `<`
	dir := `DESC`
	if !up {
		cmp = `>`
		dir = `ASC`
	}
	var otherID string
	var otherOrder int
	err = tx.QueryRowContext(ctx, `SELECT id, sort_order FROM todo_tasks WHERE group_id = ? AND archived = 0 AND
		(sort_order `+cmp+` ? OR (sort_order = ? AND (created_at `+cmp+` ? OR (created_at = ? AND id `+cmp+` ?))))
		ORDER BY sort_order `+dir+`, created_at `+dir+`, id `+dir+` LIMIT 1`,
		groupID, order, order, created, created, id).Scan(&otherID, &otherOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: already at the list boundary", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET sort_order = ? WHERE id = ?`, otherOrder, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET sort_order = ? WHERE id = ?`, order, otherID); err != nil {
		return err
	}
	return tx.Commit()
}

// ArchiveTask hides a task reversibly and removes it from the search index.
func (s *Service) ArchiveTask(ctx context.Context, id string) (Task, error) {
	if err := checkID(id); err != nil {
		return Task{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	t, err := getTaskTx(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	if t.Archived {
		return Task{}, fmt.Errorf("%w: task is already archived", ErrInvalid)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET archived = 1, updated_at = ? WHERE id = ?`, stamp(s.now()), id); err != nil {
		return Task{}, err
	}
	if err := s.indexDeleteTask(ctx, tx, id); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// RestoreTask unarchives a task. It returns to the search index only when its
// group is active; under an archived group it stays out until the group is
// restored.
func (s *Service) RestoreTask(ctx context.Context, id string) (Task, error) {
	if err := checkID(id); err != nil {
		return Task{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	t, err := getTaskTx(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	if !t.Archived {
		return Task{}, fmt.Errorf("%w: task is not archived", ErrInvalid)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET archived = 0, updated_at = ? WHERE id = ?`, stamp(s.now()), id); err != nil {
		return Task{}, err
	}
	g, err := getGroupTx(ctx, tx, t.GroupID)
	if err != nil {
		return Task{}, err
	}
	if !g.Archived {
		if err := s.indexSaveTask(ctx, tx, id, t.Title, t.Description); err != nil {
			return Task{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}
