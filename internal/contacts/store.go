// Package contacts is Falco's contact book. It is an app of its own, not part
// of any channel: a person has a name, optional notes and a group, and any
// number of contact details (an email address, a phone number, ...). Each
// detail has its own approval status, because the user trusts an address, not
// a name. Details record which plugins created or used them.
//
// Who may do what:
//   - The user can do everything, through the web interface.
//   - A plugin's agent tools (through its adapter) can list approved details,
//     add new people and details (always pending) and ask for an edit or a
//     delete. Edits and deletes wait in a queue until the user approves them.
//   - Only the user can approve an address, block it, make someone an approver
//     or mark who "me" is. No agent tool reaches those.
//
// Records are kept when a plugin is removed; plugin ids are plain text.
package contacts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Approval states of a contact detail.
const (
	Pending  = "pending"
	Approved = "approved"
	Blocked  = "blocked"
)

// Where a detail came from.
const (
	SourceUser     = "user"
	SourceOutbound = "outbound"
	SourceInbound  = "inbound"
	SourceAgent    = "agent"
)

// Size limits. They keep one bad caller from filling the book.
const (
	MaxName             = 200
	MaxNotes            = 2000
	MaxGroup            = 100
	MaxLabel            = 100
	MaxDetailsPerPerson = 20
	MaxPeople           = 5000
	// MaxAgentPending bounds the unapproved details agents can add, and
	// MaxPendingChanges bounds the edits and deletes waiting for the user.
	MaxAgentPending   = 100
	MaxPendingChanges = 50
)

// Errors returned by the store.
var (
	ErrNotFound = errors.New("contacts: not found")
	// ErrConflict means the address already belongs to someone.
	ErrConflict = errors.New("contacts: that address is already in the contact book")
	// ErrInvalid means the input is not acceptable; the message says why.
	ErrInvalid = errors.New("contacts: invalid input")
	// ErrLimit means a size limit was reached.
	ErrLimit = errors.New("contacts: limit reached")
)

// Detail is one way to reach a person.
type Detail struct {
	ID             int64    `json:"id"`
	PersonID       int64    `json:"person_id"`
	IdentifierType string   `json:"identifier_type"`
	Identifier     string   `json:"identifier"`
	Label          string   `json:"label"`
	Status         string   `json:"status"`
	IsApprover     bool     `json:"is_approver"`
	Source         string   `json:"source"`
	InstanceID     string   `json:"instance_id"`
	PluginIDs      []string `json:"plugin_ids"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// Person is one entry of the contact book.
type Person struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Notes     string   `json:"notes"`
	Group     string   `json:"group"`
	IsMe      bool     `json:"is_me"`
	Details   []Detail `json:"details"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// Store reads and writes the contact book.
type Store struct{ db *sql.DB }

// New wraps a database that has the schema installed.
func New(db *sql.DB) *Store { return &Store{db: db} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// CleanName trims a display name to one safe line of at most MaxName bytes.
func CleanName(s string) string { return oneLine(s, MaxName) }

// oneLine makes text a single trimmed line without control characters.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "")
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// checkText validates user or agent text. Text may be empty unless required;
// only notes may span several lines.
func checkText(field, s string, max int, required, multiline bool) (string, error) {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: %s is not valid text", ErrInvalid, field)
	}
	if required && s == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalid, field)
	}
	if len(s) > max {
		return "", fmt.Errorf("%w: %s is longer than %d characters", ErrInvalid, field, max)
	}
	for _, r := range s {
		if (r < 0x20 && !(multiline && (r == '\n' || r == '\t'))) || r == 0x7f {
			return "", fmt.Errorf("%w: %s contains control characters", ErrInvalid, field)
		}
	}
	return s, nil
}

const detailCols = `id, person_id, identifier_type, identifier, label, status, is_approver, source, instance_id, plugin_ids_json, created_at, updated_at`

// scanDetail reads one detail row.
func scanDetail(sc interface{ Scan(...any) error }) (Detail, error) {
	var d Detail
	var approver int
	var plugins string
	err := sc.Scan(&d.ID, &d.PersonID, &d.IdentifierType, &d.Identifier, &d.Label, &d.Status, &approver, &d.Source, &d.InstanceID, &plugins, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	d.IsApprover = approver == 1
	if json.Unmarshal([]byte(plugins), &d.PluginIDs) != nil || d.PluginIDs == nil {
		d.PluginIDs = []string{}
	}
	return d, nil
}

// withPlugin returns the list with id added once (empty ids are ignored).
func withPlugin(list []string, id string) []string {
	if id == "" {
		return list
	}
	for _, p := range list {
		if p == id {
			return list
		}
	}
	return append(list, id)
}

// pluginsJSON encodes a plugin id list for storage.
func pluginsJSON(list []string) string {
	if list == nil {
		list = []string{}
	}
	b, _ := json.Marshal(list)
	return string(b)
}

// Touch returns the detail for an address, creating a person and a detail when
// the address is new. A new detail is pending, so nobody can be messaged until
// the user says so, except details the user adds themselves, which are
// approved. The plugin is recorded as a source of the detail. An existing
// status is never changed, and an existing person is only renamed when its
// name was just the address.
func (s *Store) Touch(ctx context.Context, pluginID, instanceID, typ, identifier, name, source string) (Detail, bool, error) {
	name = CleanName(name)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, false, err
	}
	defer tx.Rollback()
	d, err := scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE identifier_type = ? AND identifier = ?`, typ, identifier))
	created := false
	switch {
	case errors.Is(err, ErrNotFound):
		var people int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM people`).Scan(&people); err != nil {
			return Detail{}, false, err
		}
		if people >= MaxPeople {
			return Detail{}, false, fmt.Errorf("%w: the contact book is full", ErrLimit)
		}
		if name == "" {
			name = identifier
		}
		status := Pending
		if source == SourceUser {
			status = Approved
		}
		ts := now()
		res, err := tx.ExecContext(ctx, `INSERT INTO people(name, created_at, updated_at) VALUES (?, ?, ?)`, name, ts, ts)
		if err != nil {
			return Detail{}, false, err
		}
		pid, _ := res.LastInsertId()
		res, err = tx.ExecContext(ctx, `INSERT INTO contact_details(person_id, identifier_type, identifier, status, source, instance_id, plugin_ids_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, pid, typ, identifier, status, source, instanceID, pluginsJSON(withPlugin(nil, pluginID)), ts, ts)
		if err != nil {
			return Detail{}, false, err
		}
		id, _ := res.LastInsertId()
		if d, err = scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id)); err != nil {
			return Detail{}, false, err
		}
		created = true
	case err != nil:
		return Detail{}, false, err
	default:
		if plugins := withPlugin(d.PluginIDs, pluginID); len(plugins) != len(d.PluginIDs) {
			if _, err := tx.ExecContext(ctx, `UPDATE contact_details SET plugin_ids_json = ?, updated_at = ? WHERE id = ?`, pluginsJSON(plugins), now(), d.ID); err != nil {
				return Detail{}, false, err
			}
			d.PluginIDs = plugins
		}
		if name != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE people SET name = ?, updated_at = ? WHERE id = ? AND name = ?`, name, now(), d.PersonID, d.Identifier); err != nil {
				return Detail{}, false, err
			}
		}
	}
	return d, created, tx.Commit()
}

// FindDetail loads a detail by its address, or returns ErrNotFound.
func (s *Store) FindDetail(ctx context.Context, typ, identifier string) (Detail, error) {
	return scanDetail(s.db.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE identifier_type = ? AND identifier = ?`, typ, identifier))
}

// GetDetail loads one detail.
func (s *Store) GetDetail(ctx context.Context, id int64) (Detail, error) {
	return scanDetail(s.db.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id))
}

// ListDetails returns details, newest first. An empty pluginID means all
// plugins, otherwise only details that plugin created or used; an empty status
// means every status.
func (s *Store) ListDetails(ctx context.Context, pluginID, status string, limit int) ([]Detail, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+detailCols+` FROM contact_details
		WHERE (? = '' OR EXISTS (SELECT 1 FROM json_each(plugin_ids_json) WHERE value = ?)) AND (? = '' OR status = ?)
		ORDER BY id DESC LIMIT ?`, pluginID, pluginID, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Detail{}
	for rows.Next() {
		d, err := scanDetail(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountPendingInbound counts the unapproved details an account made by
// receiving mail.
func (s *Store) CountPendingInbound(ctx context.Context, instanceID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE instance_id = ? AND status = 'pending' AND source = 'inbound'`, instanceID).Scan(&n)
	return n, err
}

// SetDetail changes a detail's status and approver flag. Only the user does
// this (through the web interface); no agent tool reaches it. A detail that is
// not approved cannot be an approver.
func (s *Store) SetDetail(ctx context.Context, id int64, status string, approver bool) error {
	if status != Pending && status != Approved && status != Blocked {
		return fmt.Errorf("%w: status must be pending, approved or blocked", ErrInvalid)
	}
	if status != Approved {
		approver = false
	}
	flag := 0
	if approver {
		flag = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE contact_details SET status = ?, is_approver = ?, updated_at = ? WHERE id = ?`, status, flag, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetLabel changes the label of a detail, such as "work" or "personal".
func (s *Store) SetLabel(ctx context.Context, id int64, label string) error {
	label, err := checkText("label", label, MaxLabel, false, false)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE contact_details SET label = ?, updated_at = ? WHERE id = ?`, label, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteDetail removes one detail. Logged messages keep their copy of the
// address. The person stays, even with no details left.
func (s *Store) DeleteDetail(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM contact_details WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DetailInput describes a detail to add to a person.
type DetailInput struct {
	Type       string
	Identifier string // already normalised by NormalizeIdentifier
	Label      string
	Source     string
	PluginID   string
	InstanceID string
}

// AddDetail adds a detail to a person. The detail is approved when the user
// adds it and pending otherwise. An address that already exists, on this or any
// other person, is a conflict.
func (s *Store) AddDetail(ctx context.Context, personID int64, in DetailInput) (Detail, error) {
	label, err := checkText("label", in.Label, MaxLabel, false, false)
	if err != nil {
		return Detail{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM people WHERE id = ?`, personID).Scan(&n); err != nil {
		return Detail{}, err
	}
	if n == 0 {
		return Detail{}, ErrNotFound
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE person_id = ?`, personID).Scan(&n); err != nil {
		return Detail{}, err
	}
	if n >= MaxDetailsPerPerson {
		return Detail{}, fmt.Errorf("%w: a person can have at most %d contact details", ErrLimit, MaxDetailsPerPerson)
	}
	status := Pending
	switch in.Source {
	case SourceUser:
		status = Approved
	case SourceAgent:
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE status = 'pending' AND source = 'agent'`).Scan(&n); err != nil {
			return Detail{}, err
		}
		if n >= MaxAgentPending {
			return Detail{}, fmt.Errorf("%w: too many contact details are waiting for the user's approval", ErrLimit)
		}
	}
	ts := now()
	res, err := tx.ExecContext(ctx, `INSERT INTO contact_details(person_id, identifier_type, identifier, label, status, source, instance_id, plugin_ids_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, personID, in.Type, in.Identifier, label, status, in.Source, in.InstanceID, pluginsJSON(withPlugin(nil, in.PluginID)), ts, ts)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Detail{}, ErrConflict
		}
		return Detail{}, err
	}
	id, _ := res.LastInsertId()
	d, err := scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id))
	if err != nil {
		return Detail{}, err
	}
	return d, tx.Commit()
}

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
}

// likeText escapes the characters that LIKE treats specially.
func likeText(s string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(s)
}

// ListPeople returns people matching the filter: the user ("me") first, then
// by name. Each person carries the details that match the filter.
func (s *Store) ListPeople(ctx context.Context, f Filter) ([]Person, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	like := "%" + likeText(strings.ToLower(f.Query)) + "%"
	rows, err := s.db.QueryContext(ctx, `SELECT `+personCols+` FROM people p
		WHERE (? = '' OR group_name = ?)
		AND (? = '' OR lower(name) LIKE ? ESCAPE '\' OR lower(notes) LIKE ? ESCAPE '\' OR lower(group_name) LIKE ? ESCAPE '\'
			OR EXISTS (SELECT 1 FROM contact_details d WHERE d.person_id = p.id AND (lower(d.identifier) LIKE ? ESCAPE '\' OR lower(d.label) LIKE ? ESCAPE '\')))
		ORDER BY is_me DESC, name COLLATE NOCASE, id LIMIT ?`,
		f.Group, f.Group, f.Query, like, like, like, like, like, f.Limit)
	if err != nil {
		return nil, err
	}
	people := []Person{}
	byID := map[int64]int{}
	for rows.Next() {
		p, err := scanPerson(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		byID[p.ID] = len(people)
		people = append(people, p)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(people) == 0 {
		return people, nil
	}
	drows, err := s.db.QueryContext(ctx, `SELECT `+detailCols+` FROM contact_details
		WHERE person_id IN (SELECT id FROM people WHERE (? = '' OR group_name = ?)) ORDER BY person_id, id`, f.Group, f.Group)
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
	if err := drows.Err(); err != nil {
		return nil, err
	}
	if f.Status == "" && len(f.Types) == 0 {
		return people, nil
	}
	kept := people[:0]
	for _, p := range people {
		if len(p.Details) > 0 {
			kept = append(kept, p)
		}
	}
	return kept, nil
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
