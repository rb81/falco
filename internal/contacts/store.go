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
