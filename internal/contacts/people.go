// This file holds the store operations on people: create, update, delete, the
// "me" marker and single-person lookups.

package contacts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PersonInput is the data of a new person.
type PersonInput struct {
	Name  string
	Notes string
	Group string
}

// CreatePerson adds a person with no details yet.
func (s *Store) CreatePerson(ctx context.Context, in PersonInput) (Person, error) {
	name, err := checkText("name", CleanName(in.Name), MaxName, true, false)
	if err != nil {
		return Person{}, err
	}
	notes, err := checkText("notes", in.Notes, MaxNotes, false, true)
	if err != nil {
		return Person{}, err
	}
	group, err := checkText("group", oneLine(in.Group, MaxGroup), MaxGroup, false, false)
	if err != nil {
		return Person{}, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM people`).Scan(&n); err != nil {
		return Person{}, err
	}
	if n >= MaxPeople {
		return Person{}, fmt.Errorf("%w: the contact book is full", ErrLimit)
	}
	ts := now()
	res, err := s.db.ExecContext(ctx, `INSERT INTO people(name, notes, group_name, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, name, notes, group, ts, ts)
	if err != nil {
		return Person{}, err
	}
	id, _ := res.LastInsertId()
	return s.GetPerson(ctx, id)
}

// PersonUpdate lists the fields to change; nil fields stay as they are.
type PersonUpdate struct {
	Name  *string
	Notes *string
	Group *string
}

// UpdatePerson changes a person's name, notes or group.
func (s *Store) UpdatePerson(ctx context.Context, id int64, in PersonUpdate) (Person, error) {
	p, err := s.GetPerson(ctx, id)
	if err != nil {
		return Person{}, err
	}
	if in.Name != nil {
		if p.Name, err = checkText("name", CleanName(*in.Name), MaxName, true, false); err != nil {
			return Person{}, err
		}
	}
	if in.Notes != nil {
		if p.Notes, err = checkText("notes", *in.Notes, MaxNotes, false, true); err != nil {
			return Person{}, err
		}
	}
	if in.Group != nil {
		if p.Group, err = checkText("group", oneLine(*in.Group, MaxGroup), MaxGroup, false, false); err != nil {
			return Person{}, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE people SET name = ?, notes = ?, group_name = ?, updated_at = ? WHERE id = ?`, p.Name, p.Notes, p.Group, now(), id); err != nil {
		return Person{}, err
	}
	return s.GetPerson(ctx, id)
}

// DeletePerson removes a person and all their details. Logged messages keep
// their copy of the addresses.
func (s *Store) DeletePerson(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM people WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetMe marks a person as the user, or clears the mark. Only one person is "me"
// at a time, so marking someone moves the mark. Only the user does this.
func (s *Store) SetMe(ctx context.Context, id int64, me bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM people WHERE id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE people SET is_me = 0 WHERE is_me = 1 AND id <> ?`, id); err != nil {
		return err
	}
	flag := 0
	if me {
		flag = 1
	}
	if _, err := tx.ExecContext(ctx, `UPDATE people SET is_me = ?, updated_at = ? WHERE id = ?`, flag, now(), id); err != nil {
		return err
	}
	return tx.Commit()
}

// Me returns the person marked as the user, or ErrNotFound.
func (s *Store) Me(ctx context.Context) (Person, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM people WHERE is_me = 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, ErrNotFound
	}
	if err != nil {
		return Person{}, err
	}
	return s.GetPerson(ctx, id)
}

const personCols = `id, name, notes, group_name, is_me, created_at, updated_at`

// scanPerson reads one person row (without details).
func scanPerson(sc interface{ Scan(...any) error }) (Person, error) {
	var p Person
	var me int
	err := sc.Scan(&p.ID, &p.Name, &p.Notes, &p.Group, &me, &p.CreatedAt, &p.UpdatedAt)
	p.IsMe = me == 1
	p.Details = []Detail{}
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// GetPerson loads one person with all details.
func (s *Store) GetPerson(ctx context.Context, id int64) (Person, error) {
	p, err := scanPerson(s.db.QueryRowContext(ctx, `SELECT `+personCols+` FROM people WHERE id = ?`, id))
	if err != nil {
		return Person{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE person_id = ? ORDER BY id`, id)
	if err != nil {
		return Person{}, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanDetail(rows)
		if err != nil {
			return Person{}, err
		}
		p.Details = append(p.Details, d)
	}
	return p, rows.Err()
}
