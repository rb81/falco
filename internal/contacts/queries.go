// This file holds the contact book queries: the people filter, the list
// search and the group names, plus a small list helper.

package contacts

import (
	"context"
	"strings"
)

// Filter narrows ListPeople. Zero values match everything.
type Filter struct {
	// Query matches the name, notes, group, an address or a label.
	Query string
	// Group matches the group exactly.
	Group string
	// Status keeps only people with a detail in that status, and shows only
	// those details.
	Status string
	// Types keeps only details of these identifier types (and the people who
	// have one).
	Types []string
	// Limit bounds the number of people; zero means 200.
	Limit int
	// Offset skips that many matching people, to read the next page.
	Offset int
}

// likeText escapes the characters that LIKE treats specially.
func likeText(s string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(s)
}

// ListPeople returns people matching the filter: the user ("me") first, then
// by name. Each person carries the details that match the filter. The status
// and type filters are applied in the query, so Limit and Offset page through
// exactly the matching people.
func (s *Store) ListPeople(ctx context.Context, f Filter) ([]Person, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	like := "%" + likeText(strings.ToLower(f.Query)) + "%"
	args := []any{f.Group, f.Group, f.Query, like, like, like, like, like}
	// A status or type filter keeps only people with a matching detail.
	detailSQL := ""
	if f.Status != "" || len(f.Types) > 0 {
		detailSQL = " AND EXISTS (SELECT 1 FROM contact_details d WHERE d.person_id = p.id"
		if f.Status != "" {
			detailSQL += " AND d.status = ?"
			args = append(args, f.Status)
		}
		if len(f.Types) > 0 {
			detailSQL += " AND d.identifier_type IN (" + strings.TrimSuffix(strings.Repeat("?,", len(f.Types)), ",") + ")"
			for _, t := range f.Types {
				args = append(args, t)
			}
		}
		detailSQL += ")"
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+personCols+` FROM people p
		WHERE (? = '' OR group_name = ?)
		AND (? = '' OR lower(name) LIKE ? ESCAPE '\' OR lower(notes) LIKE ? ESCAPE '\' OR lower(group_name) LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM contact_details d WHERE d.person_id = p.id AND (lower(d.identifier) LIKE ? ESCAPE '\' OR lower(d.label) LIKE ? ESCAPE '\')))`+detailSQL+`
		ORDER BY is_me DESC, name COLLATE NOCASE, id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	people := []Person{}
	byID := map[int64]int{}
	ids := []any{}
	for rows.Next() {
		p, err := scanPerson(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		byID[p.ID] = len(people)
		ids = append(ids, p.ID)
		people = append(people, p)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(people) == 0 {
		return people, nil
	}
	drows, err := s.db.QueryContext(ctx, `SELECT `+detailCols+` FROM contact_details
		WHERE person_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) ORDER BY person_id, id`, ids...)
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		d, err := scanDetail(drows)
		if err != nil {
			return nil, err
		}
		i, ok := byID[d.PersonID]
		if !ok || (f.Status != "" && d.Status != f.Status) || (len(f.Types) > 0 && !contains(f.Types, d.IdentifierType)) {
			continue
		}
		people[i].Details = append(people[i].Details, d)
	}
	return people, drows.Err()
}

// Groups lists the group names in use, alphabetically.
func (s *Store) Groups(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT group_name FROM people WHERE group_name <> '' ORDER BY group_name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// contains reports whether list has v.
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
