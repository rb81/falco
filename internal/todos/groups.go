// This file holds the group operations of the To-do store: create, read,
// partial update, paged and searched lists, reordering, the reversible
// archive/restore, and permanent deletion. Every write runs in one transaction
// and, when a content store is configured, changes the search index in that
// same transaction.
package todos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"unicode/utf8"
)

const groupCols = `id, name, description, sort_order, archived, created_at, updated_at`

// scanGroup reads one group row.
func scanGroup(sc interface{ Scan(...any) error }) (Group, error) {
	var g Group
	var archived int
	var created, updated string
	err := sc.Scan(&g.ID, &g.Name, &g.Description, &g.SortOrder, &archived, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, err
	}
	g.Archived = archived == 1
	if g.CreatedAt, err = parseStamp(created); err != nil {
		return g, err
	}
	if g.UpdatedAt, err = parseStamp(updated); err != nil {
		return g, err
	}
	return g, nil
}

// getGroupTx loads one group inside a transaction.
func getGroupTx(ctx context.Context, tx *sql.Tx, id string) (Group, error) {
	return scanGroup(tx.QueryRowContext(ctx, `SELECT `+groupCols+` FROM todo_groups WHERE id = ?`, id))
}

// GetGroup loads one group.
func (s *Service) GetGroup(ctx context.Context, id string) (Group, error) {
	if err := checkID(id); err != nil {
		return Group{}, err
	}
	return scanGroup(s.db.QueryRowContext(ctx, `SELECT `+groupCols+` FROM todo_groups WHERE id = ?`, id))
}

// CreateGroup validates and stores a new group as active, at the end of the
// order, and indexes it. Caps fail the write with no partial change.
func (s *Service) CreateGroup(ctx context.Context, name, description string) (Group, error) {
	if !validRunes(name, MaxGroupNameRunes) || utf8.RuneCountInString(name) < 1 {
		return Group{}, fmt.Errorf("%w: group name is required and limited to %d code points", ErrInvalid, MaxGroupNameRunes)
	}
	if !validBytes(description, MaxGroupDescBytes) {
		return Group{}, fmt.Errorf("%w: group description is limited to %d bytes", ErrInvalid, MaxGroupDescBytes)
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	var total, active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(1 - archived), 0) FROM todo_groups`).Scan(&total, &active); err != nil {
		return Group{}, err
	}
	if total >= s.maxTotalGroups {
		return Group{}, fmt.Errorf("%w: at most %d groups in total", ErrTooMany, s.maxTotalGroups)
	}
	if active >= s.maxActiveGroups {
		return Group{}, fmt.Errorf("%w: at most %d active groups", ErrTooMany, s.maxActiveGroups)
	}
	id, err := newID()
	if err != nil {
		return Group{}, err
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order), 0) + 1 FROM todo_groups`).Scan(&order); err != nil {
		return Group{}, err
	}
	now := stamp(s.now())
	if _, err := tx.ExecContext(ctx, `INSERT INTO todo_groups(id, name, description, sort_order, archived, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, ?, ?)`, id, name, description, order, now, now); err != nil {
		return Group{}, err
	}
	if err := s.indexSaveGroup(ctx, tx, id, name, description); err != nil {
		return Group{}, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return s.GetGroup(ctx, id)
}

// UpdateGroup applies a partial update. A stale ExpectedUpdatedAt fails with
// ErrConflict and changes nothing. An Archived flag toggles the reversible
// archive in the same transaction (with the same index effects and the same
// active-cap conflict as RestoreGroup), so editing can un-archive a group.
func (s *Service) UpdateGroup(ctx context.Context, id string, p GroupPatch) (Group, error) {
	if err := checkID(id); err != nil {
		return Group{}, err
	}
	if p.Name != nil && (!validRunes(*p.Name, MaxGroupNameRunes) || utf8.RuneCountInString(*p.Name) < 1) {
		return Group{}, fmt.Errorf("%w: group name is required and limited to %d code points", ErrInvalid, MaxGroupNameRunes)
	}
	if p.Description != nil && !validBytes(*p.Description, MaxGroupDescBytes) {
		return Group{}, fmt.Errorf("%w: group description is limited to %d bytes", ErrInvalid, MaxGroupDescBytes)
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	g, err := getGroupTx(ctx, tx, id)
	if err != nil {
		return Group{}, err
	}
	if !p.ExpectedUpdatedAt.IsZero() && !g.UpdatedAt.Equal(p.ExpectedUpdatedAt) {
		return Group{}, fmt.Errorf("%w: stale group version", ErrConflict)
	}
	name, description := g.Name, g.Description
	if p.Name != nil {
		name = *p.Name
	}
	if p.Description != nil {
		description = *p.Description
	}
	archived := g.Archived
	if p.Archived != nil {
		archived = *p.Archived
	}
	if archived && !g.Archived {
		// Archiving hides the group and its tasks from the index.
		if err := s.indexDeleteGroup(ctx, tx, id); err != nil {
			return Group{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM todo_tasks WHERE group_id = ?`, id)
		if err != nil {
			return Group{}, err
		}
		var taskIDs []string
		for rows.Next() {
			var tid string
			if err := rows.Scan(&tid); err != nil {
				rows.Close()
				return Group{}, err
			}
			taskIDs = append(taskIDs, tid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Group{}, err
		}
		for _, tid := range taskIDs {
			if err := s.indexDeleteTask(ctx, tx, tid); err != nil {
				return Group{}, err
			}
		}
	} else if !archived && g.Archived {
		// Restoring over the active-group cap is a conflict, as in RestoreGroup.
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM todo_groups WHERE archived = 0`).Scan(&active); err != nil {
			return Group{}, err
		}
		if active >= s.maxActiveGroups {
			return Group{}, fmt.Errorf("%w: restoring would exceed %d active groups", ErrConflict, s.maxActiveGroups)
		}
		if err := s.indexSaveGroup(ctx, tx, id, name, description); err != nil {
			return Group{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, title, description FROM todo_tasks WHERE group_id = ? AND archived = 0`, id)
		if err != nil {
			return Group{}, err
		}
		type entry struct{ id, title, description string }
		var entries []entry
		for rows.Next() {
			var e entry
			if err := rows.Scan(&e.id, &e.title, &e.description); err != nil {
				rows.Close()
				return Group{}, err
			}
			entries = append(entries, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Group{}, err
		}
		for _, e := range entries {
			if err := s.indexSaveTask(ctx, tx, e.id, e.title, e.description); err != nil {
				return Group{}, err
			}
		}
	}
	archInt := 0
	if archived {
		archInt = 1
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_groups SET name = ?, description = ?, archived = ?, updated_at = ? WHERE id = ?`,
		name, description, archInt, stamp(s.now()), id); err != nil {
		return Group{}, err
	}
	if archived == g.Archived && !archived {
		// An active group's name or description may have changed.
		if err := s.indexSaveGroup(ctx, tx, id, name, description); err != nil {
			return Group{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return s.GetGroup(ctx, id)
}

// ListGroups returns one page of groups, ordered by sort_order, created_at, id.
// The query is a literal substring match applied before paging.
func (s *Service) ListGroups(ctx context.Context, q ListQuery) (GroupList, error) {
	if err := q.normalize(); err != nil {
		return GroupList{}, err
	}
	where := archivedWhere("archived", q.Archived)
	args := []any{}
	if q.Query != "" {
		where += ` AND (name LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')`
		pat := likePattern(q.Query)
		args = append(args, pat, pat)
	}
	var out GroupList
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM todo_groups WHERE `+where, args...).Scan(&out.Total); err != nil {
		return GroupList{}, err
	}
	args = append(args, q.Limit, q.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+groupCols+` FROM todo_groups WHERE `+where+
		` ORDER BY sort_order, created_at, id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return GroupList{}, err
	}
	defer rows.Close()
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return GroupList{}, err
		}
		out.Groups = append(out.Groups, g)
	}
	if err := rows.Err(); err != nil {
		return GroupList{}, err
	}
	if q.Offset+len(out.Groups) < out.Total {
		out.More = true
		out.NextOffset = q.Offset + len(out.Groups)
	}
	return out, nil
}

// MoveGroup swaps an active group with its neighbour in the order: up means
// earlier. At the list boundary there is no neighbour and the call fails.
func (s *Service) MoveGroup(ctx context.Context, id string, up bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var order int
	var created string
	if err := tx.QueryRowContext(ctx, `SELECT sort_order, created_at FROM todo_groups WHERE id = ? AND archived = 0`, id).Scan(&order, &created); err != nil {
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
	err = tx.QueryRowContext(ctx, `SELECT id, sort_order FROM todo_groups WHERE archived = 0 AND
		(sort_order `+cmp+` ? OR (sort_order = ? AND (created_at `+cmp+` ? OR (created_at = ? AND id `+cmp+` ?))))
		ORDER BY sort_order `+dir+`, created_at `+dir+`, id `+dir+` LIMIT 1`,
		order, order, created, created, id).Scan(&otherID, &otherOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: already at the list boundary", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_groups SET sort_order = ? WHERE id = ?`, otherOrder, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_groups SET sort_order = ? WHERE id = ?`, order, otherID); err != nil {
		return err
	}
	return tx.Commit()
}

// ArchiveGroup hides a group and its tasks. It is reversible with RestoreGroup;
// the group and all its task entries leave the search index.
func (s *Service) ArchiveGroup(ctx context.Context, id string) (Group, error) {
	if err := checkID(id); err != nil {
		return Group{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	g, err := getGroupTx(ctx, tx, id)
	if err != nil {
		return Group{}, err
	}
	if g.Archived {
		return Group{}, fmt.Errorf("%w: group is already archived", ErrInvalid)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_groups SET archived = 1, updated_at = ? WHERE id = ?`, stamp(s.now()), id); err != nil {
		return Group{}, err
	}
	if err := s.indexDeleteGroup(ctx, tx, id); err != nil {
		return Group{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM todo_tasks WHERE group_id = ?`, id)
	if err != nil {
		return Group{}, err
	}
	var taskIDs []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			rows.Close()
			return Group{}, err
		}
		taskIDs = append(taskIDs, tid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Group{}, err
	}
	for _, tid := range taskIDs {
		if err := s.indexDeleteTask(ctx, tx, tid); err != nil {
			return Group{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return s.GetGroup(ctx, id)
}

// RestoreGroup makes an archived group active again. Restoring over the
// active-group cap fails with ErrConflict. Only tasks that are not individually
// archived return to the search index.
func (s *Service) RestoreGroup(ctx context.Context, id string) (Group, error) {
	if err := checkID(id); err != nil {
		return Group{}, err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, err
	}
	defer tx.Rollback()
	g, err := getGroupTx(ctx, tx, id)
	if err != nil {
		return Group{}, err
	}
	if !g.Archived {
		return Group{}, fmt.Errorf("%w: group is not archived", ErrInvalid)
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM todo_groups WHERE archived = 0`).Scan(&active); err != nil {
		return Group{}, err
	}
	if active >= s.maxActiveGroups {
		return Group{}, fmt.Errorf("%w: restoring would exceed %d active groups", ErrConflict, s.maxActiveGroups)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE todo_groups SET archived = 0, updated_at = ? WHERE id = ?`, stamp(s.now()), id); err != nil {
		return Group{}, err
	}
	if err := s.indexSaveGroup(ctx, tx, id, g.Name, g.Description); err != nil {
		return Group{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, title, description FROM todo_tasks WHERE group_id = ? AND archived = 0`, id)
	if err != nil {
		return Group{}, err
	}
	type entry struct{ id, title, description string }
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.title, &e.description); err != nil {
			rows.Close()
			return Group{}, err
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Group{}, err
	}
	for _, e := range entries {
		if err := s.indexSaveTask(ctx, tx, e.id, e.title, e.description); err != nil {
			return Group{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Group{}, err
	}
	return s.GetGroup(ctx, id)
}

// DeleteGroup permanently removes a group with all its tasks. Unlike archiving
// this cannot be undone: the rows, their prerequisites and their search index
// entries are gone. The tasks and prerequisites go with the group through the
// schema's cascades, so only the index entries are removed one by one here.
func (s *Service) DeleteGroup(ctx context.Context, id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	defer s.lockWrite()()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := getGroupTx(ctx, tx, id); err != nil {
		return err
	}
	if err := s.indexDeleteGroup(ctx, tx, id); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM todo_tasks WHERE group_id = ?`, id)
	if err != nil {
		return err
	}
	var taskIDs []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			rows.Close()
			return err
		}
		taskIDs = append(taskIDs, tid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, tid := range taskIDs {
		if err := s.indexDeleteTask(ctx, tx, tid); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM todo_groups WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
