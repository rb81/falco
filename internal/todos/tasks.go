// This file holds the task operations of the To-do store: create, read, partial
// update, paged and searched lists, reordering, archive/restore, permanent
// deletion, and the prerequisite graph. Prerequisites are informational,
// same-group and capped; cycles, cross-group links and unknown ids are rejected
// in the same transaction as the write, so a rejected write leaves no partial
// change.
package todos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

const taskCols = `id, group_id, title, description, owner, status, priority, due_at, due_zone, recurrence, remind_before, sort_order, archived, completed_at, cancelled_at, created_at, updated_at, reminder_sent`

// scanTask reads one task row. reminder_sent is stored but not part of Task:
// it only arms the poller, and the owner never edits it.
func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var archived, sent int
	var due, completed, cancelled, created, updated string
	err := sc.Scan(&t.ID, &t.GroupID, &t.Title, &t.Description, &t.Owner, &t.Status, &t.Priority,
		&due, &t.DueZone, &t.Recurrence, &t.RemindBefore, &t.SortOrder, &archived, &completed, &cancelled, &created, &updated, &sent)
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

// prereqsOf loads a task's prerequisite ids, sorted, and how many of them are
// completed. Prerequisites are informational, so the done count is a readout,
// never a gate.
func prereqsOf(ctx context.Context, q querier, id string) ([]string, int, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.depends_on, t.status FROM todo_task_deps d
		JOIN todo_tasks t ON t.id = d.depends_on WHERE d.task_id = ? ORDER BY d.depends_on`, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []string
	done := 0
	for rows.Next() {
		var dep, status string
		if err := rows.Scan(&dep, &status); err != nil {
			return nil, 0, err
		}
		out = append(out, dep)
		if status == StatusCompleted {
			done++
		}
	}
	return out, done, rows.Err()
}

// GetTask loads one task with its prerequisites and their done count.
func (s *Service) GetTask(ctx context.Context, id string) (Task, error) {
	if err := checkID(id); err != nil {
		return Task{}, err
	}
	t, err := scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM todo_tasks WHERE id = ?`, id))
	if err != nil {
		return Task{}, err
	}
	if t.Prereqs, t.PrereqsDone, err = prereqsOf(ctx, s.db, t.ID); err != nil {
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

// validateTaskFields checks the editable fields of a task: text limits, the
// priority, the due zone, the recurrence rule and the reminder offset. A
// reminder needs a due time — without one there is nothing to be reminded
// about, so the write is refused instead of arming a nudge that never fires.
func validateTaskFields(title, description, owner, priority, zone, recurrence string, remind int, due time.Time) error {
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
	if !validRecurrence(recurrence) {
		return fmt.Errorf("%w: recurrence must be empty, daily, weekly or monthly", ErrInvalid)
	}
	if !validRemind(remind) {
		return fmt.Errorf("%w: remind_before must be 0 to %d minutes", ErrInvalid, MaxRemindBeforeMinutes)
	}
	if remind > 0 && due.IsZero() {
		return fmt.Errorf("%w: a reminder needs a due time (set the due time or clear remind_before)", ErrInvalid)
	}
	return nil
}

// CreateTask validates and stores a new open task at the end of its group's
// order, with its prerequisites, recurrence rule and reminder offset, and
// indexes it when its group is active.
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
	if err := validateTaskFields(in.Title, in.Description, in.Owner, priority, in.DueZone, in.Recurrence, in.RemindBefore, in.DueAt); err != nil {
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, description, owner, status, priority, due_at, due_zone, recurrence, remind_before, sort_order, archived, completed_at, cancelled_at, created_at, updated_at, reminder_sent)
		VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?, 0, '', '', ?, ?, 0)`,
		id, in.GroupID, in.Title, in.Description, in.Owner, priority, due, in.DueZone, in.Recurrence, in.RemindBefore, order, now, now); err != nil {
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
// ExpectedUpdatedAt fails with ErrConflict. A GroupID pointing at another group
// moves the task: it is appended at the end of the target group's order and its
// prerequisites are cleared unless the same patch supplies new ones valid in
// the target group (reverse links from the old group are dropped, because
// prerequisites are always same-group). An Archived flag toggles the
// reversible archive, so editing can restore an archived task. Completing a
// recurring task spawns its next occurrence in the same transaction. Every
// accepted write bumps updated_at and re-arms the one-shot reminder when the
// due time or the reminder offset changed.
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
	// Resolve a group move first: the target group rules the prerequisite
	// checks and the search-index decision below.
	groupID := t.GroupID
	moving := false
	var g Group
	if p.GroupID != nil && *p.GroupID != t.GroupID {
		if err := checkID(*p.GroupID); err != nil {
			return Task{}, err
		}
		if g, err = getGroupTx(ctx, tx, *p.GroupID); err != nil {
			return Task{}, err
		}
		if g.Archived {
			return Task{}, fmt.Errorf("%w: the target group is archived; restore it first", ErrInvalid)
		}
		groupID = *p.GroupID
		moving = true
	} else if g, err = getGroupTx(ctx, tx, groupID); err != nil {
		return Task{}, err
	}
	title, description, owner := t.Title, t.Description, t.Owner
	status, priority, zone := t.Status, t.Priority, t.DueZone
	recurrence, remind := t.Recurrence, t.RemindBefore
	archived := t.Archived
	due := t.DueAt
	sortOrder := t.SortOrder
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
	if p.Recurrence != nil {
		recurrence = *p.Recurrence
	}
	if p.RemindBefore != nil {
		remind = *p.RemindBefore
	}
	if p.Archived != nil {
		archived = *p.Archived
	}
	if moving {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order), 0) + 1 FROM todo_tasks WHERE group_id = ?`, groupID).Scan(&sortOrder); err != nil {
			return Task{}, err
		}
	}
	if zone != "" && due.IsZero() {
		return Task{}, fmt.Errorf("%w: a due zone needs a due time", ErrInvalid)
	}
	if err := validateTaskFields(title, description, owner, priority, zone, recurrence, remind, due); err != nil {
		return Task{}, err
	}
	if p.Status != nil && !validStatus(status) {
		return Task{}, fmt.Errorf("%w: status", ErrInvalid)
	}
	// Prerequisites: the new set replaces the old one atomically. A group move
	// without a new set clears them, because they can only live in one group.
	oldPrereqs, _, err := prereqsOf(ctx, tx, id)
	if err != nil {
		return Task{}, err
	}
	newPrereqs := oldPrereqs
	if p.Prereqs != nil {
		newPrereqs = *p.Prereqs
	} else if moving {
		newPrereqs = nil
	}
	if p.Prereqs != nil || moving {
		if err := checkPrereqs(ctx, tx, groupID, id, newPrereqs); err != nil {
			return Task{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM todo_task_deps WHERE task_id = ?`, id); err != nil {
			return Task{}, err
		}
		for _, dep := range newPrereqs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES (?, ?)`, id, dep); err != nil {
				return Task{}, err
			}
		}
	}
	if moving {
		// Tasks of the old group that depended on this one lose the link: a
		// prerequisite must stay inside one group.
		if _, err := tx.ExecContext(ctx, `DELETE FROM todo_task_deps WHERE depends_on = ?`, id); err != nil {
			return Task{}, err
		}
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
	// Re-arm the one-shot reminder when the due time or the offset changed.
	var sent int
	if err := tx.QueryRowContext(ctx, `SELECT reminder_sent FROM todo_tasks WHERE id = ?`, id).Scan(&sent); err != nil {
		return Task{}, err
	}
	if p.DueAt != nil || p.RemindBefore != nil {
		sent = 0
	}
	dueText := ""
	if !due.IsZero() {
		dueText = stamp(due)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_tasks SET title = ?, description = ?, owner = ?, status = ?, priority = ?, due_at = ?, due_zone = ?, recurrence = ?, remind_before = ?, group_id = ?, sort_order = ?, archived = ?, completed_at = ?, cancelled_at = ?, updated_at = ?, reminder_sent = ? WHERE id = ?`,
		title, description, owner, status, priority, dueText, zone, recurrence, remind, groupID, sortOrder, archived, stamp2(completed), stamp2(cancelled), stamp(now), sent, id); err != nil {
		return Task{}, err
	}
	// A task is indexed only while its (possibly new) group is active and it is
	// not archived.
	if !g.Archived && !archived {
		if err := s.indexSaveTask(ctx, tx, id, title, description); err != nil {
			return Task{}, err
		}
	} else if err := s.indexDeleteTask(ctx, tx, id); err != nil {
		return Task{}, err
	}
	// Completing a recurring task spawns the next occurrence in the same
	// transaction, unless the task cap is reached (the completion itself then
	// still stands).
	if status == StatusCompleted && t.Status != StatusCompleted && recurrence != RecurrenceNone {
		if err := s.spawnNextOccurrence(ctx, tx, t, g, groupID, title, description, owner, priority, due, zone, recurrence, remind, newPrereqs, now); err != nil {
			return Task{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return s.GetTask(ctx, id)
}

// spawnNextOccurrence inserts the next instance of a completed recurring task
// inside the caller's transaction: same group and fields, due time advanced by
// the rule (in the task's zone, skipping occurrences already in the past), open
// status, fresh reminder, copied prerequisites, appended at the end of the
// group's order. At the total-task cap it does nothing.
func (s *Service) spawnNextOccurrence(ctx context.Context, tx *sql.Tx, old Task, g Group, groupID, title, description, owner, priority string, due time.Time, zone, recurrence string, remind int, prereqs []string, now time.Time) error {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM todo_tasks`).Scan(&total); err != nil {
		return err
	}
	if total >= s.maxTotalTasks {
		return nil
	}
	id, err := newID()
	if err != nil {
		return err
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order), 0) + 1 FROM todo_tasks WHERE group_id = ?`, groupID).Scan(&order); err != nil {
		return err
	}
	nextDue := advanceDue(due, zone, recurrence, now)
	dueText := ""
	if !nextDue.IsZero() {
		dueText = stamp(nextDue)
	}
	ts := stamp(now)
	if _, err := tx.ExecContext(ctx, `INSERT INTO todo_tasks(id, group_id, title, description, owner, status, priority, due_at, due_zone, recurrence, remind_before, sort_order, archived, completed_at, cancelled_at, created_at, updated_at, reminder_sent)
		VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?, 0, '', '', ?, ?, 0)`,
		id, groupID, title, description, owner, priority, dueText, zone, recurrence, remind, order, ts, ts); err != nil {
		return err
	}
	for _, dep := range prereqs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO todo_task_deps(task_id, depends_on) VALUES (?, ?)`, id, dep); err != nil {
			return err
		}
	}
	if !g.Archived {
		if err := s.indexSaveTask(ctx, tx, id, title, description); err != nil {
			return err
		}
	}
	return nil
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
	if q.Owner != "" {
		// Exact label, ASCII case-insensitive (NOCASE folds ASCII only, like LIKE).
		where += ` AND owner = ? COLLATE NOCASE`
		args = append(args, q.Owner)
	}
	if q.Priority != "" {
		where += ` AND priority = ?`
		args = append(args, q.Priority)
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
		if out.Tasks[i].Prereqs, out.Tasks[i].PrereqsDone, err = prereqsOf(ctx, s.db, out.Tasks[i].ID); err != nil {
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

// DeleteTask permanently removes one task with its prerequisites and search
// index entries. Unlike archiving this cannot be undone. Prerequisite rows in
// both directions go through the schema's cascades.
func (s *Service) DeleteTask(ctx context.Context, id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := getTaskTx(ctx, tx, id); err != nil {
		return err
	}
	if err := s.indexDeleteTask(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM todo_tasks WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
