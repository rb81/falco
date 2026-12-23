// Package todos is Falco's personal to-do store: named groups of tasks with an
// owner label, status, priority, an optional due time, same-group prerequisites,
// recurrence, task-native reminders and an explicit order. To-dos are core
// data: no adapter, plugin or vendor is involved, they are separate from
// workers and timers, and deleting means archiving, which is always reversible.
// When a content store is configured, names and descriptions are indexed under
// the "todo" kind in the same transaction as the data change. See docs/todos.md.
package todos

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "time/tzdata"

	"falco/internal/cards"
	"falco/internal/content"
)

// Limits. Caps fail a write cleanly with no partial change.
const (
	MaxActiveGroups   = 100
	MaxTotalGroups    = 10000
	MaxTotalTasks     = 10000
	MaxPrereqs        = 20
	MaxGroupNameRunes = 120
	MaxGroupDescBytes = 2000
	MaxTaskTitleRunes = 200
	MaxTaskDescBytes  = 8000
	MaxOwnerRunes     = 100
	MaxZoneRunes      = 128
	MaxQueryRunes     = 256
	// MaxLimit and MaxOffset bound agent list calls; WebPageSize is the web UI's page.
	MaxLimit    = 50
	MaxOffset   = 10000
	WebPageSize = 20
	// Kind is the content-store kind To-do text is indexed under.
	Kind = "todo"
)

// Statuses. Overdue is derived, never stored.
const (
	StatusOpen       = "open"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusCancelled  = "cancelled"
)

// Priorities.
const (
	PriorityLow    = "low"
	PriorityNormal = "normal"
	PriorityHigh   = "high"
)

// Recurrence rules. An empty rule means a one-off task; completing a recurring
// task spawns the next occurrence in the same group.
const (
	RecurrenceNone    = ""
	RecurrenceDaily   = "daily"
	RecurrenceWeekly  = "weekly"
	RecurrenceMonthly = "monthly"
)

// MaxRemindBeforeMinutes caps the task-native reminder offset (about a year).
const MaxRemindBeforeMinutes = 525600

// Errors a caller can test with errors.Is.
var (
	ErrInvalid  = errors.New("todos: invalid input")
	ErrNotFound = errors.New("todos: not found")
	ErrTooMany  = errors.New("todos: limit reached")
	ErrConflict = errors.New("todos: conflict")
)

// ArchivedFilter selects which rows a list returns.
type ArchivedFilter string

const (
	ActiveOnly   ArchivedFilter = "active"
	ArchivedOnly ArchivedFilter = "archived"
	All          ArchivedFilter = "all"
)

// Group is one named task group.
type Group struct {
	ID          string
	Name        string
	Description string
	SortOrder   int
	Archived    bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Task is one to-do. DueAt is zero when the task has no due time; CompletedAt
// and CancelledAt are zero unless the matching status was set. Recurrence is
// one of the Recurrence* rules (empty for a one-off task); RemindBefore is the
// task-native reminder offset in minutes (0 means no reminder) and PrereqsDone
// counts how many prerequisites are completed.
type Task struct {
	ID           string
	GroupID      string
	Title        string
	Description  string
	Owner        string
	Status       string
	Priority     string
	DueAt        time.Time
	DueZone      string
	Recurrence   string
	RemindBefore int
	SortOrder    int
	Archived     bool
	CompletedAt  time.Time
	CancelledAt  time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Prereqs      []string
	PrereqsDone  int
}

// Overdue reports whether the task is overdue at now. Only open or in-progress,
// non-archived tasks whose due instant is before now are overdue; completed
// and cancelled take precedence.
func (t Task) Overdue(now time.Time) bool {
	if t.Archived || (t.Status != StatusOpen && t.Status != StatusInProgress) || t.DueAt.IsZero() {
		return false
	}
	return t.DueAt.Before(now)
}

// ListQuery is one paged, filtered, text-searched list call. Invalid filters
// are errors, not ignored. Status, Owner and Priority apply to task lists only.
type ListQuery struct {
	Query    string         // case-insensitive substring over name/title and description
	Archived ArchivedFilter // empty means active only
	Status   string         // task lists only; empty means every status
	Owner    string         // task lists only; exact owner label, ASCII case-insensitive
	Priority string         // task lists only; empty means every priority
	Limit    int            // empty means MaxLimit
	Offset   int
}

// GroupList is one page of groups.
type GroupList struct {
	Groups     []Group
	Total      int
	More       bool
	NextOffset int
}

// TaskList is one page of tasks.
type TaskList struct {
	Tasks      []Task
	Total      int
	More       bool
	NextOffset int
}

// GroupPatch is a partial update of a group. ExpectedUpdatedAt, when non-zero,
// must match the stored updated_at; a stale version fails with ErrConflict.
// Archived toggles the reversible archive, so editing can restore an archived
// group; restoring over the active-group cap fails with ErrConflict.
type GroupPatch struct {
	Name              *string
	Description       *string
	Archived          *bool
	ExpectedUpdatedAt time.Time
}

// TaskInput describes a new task.
type TaskInput struct {
	GroupID      string
	Title        string
	Description  string
	Owner        string
	Priority     string // empty means normal
	DueAt        time.Time
	DueZone      string
	Recurrence   string // empty means a one-off task
	RemindBefore int    // minutes before the due time; 0 means no reminder
	Prereqs      []string
}

// TaskPatch is a partial update of a task. Prereqs, when non-nil, replaces the
// whole prerequisite set atomically. A DueAt pointer to the zero time clears
// the due time. GroupID, when set to another group, moves the task there: it
// keeps its own archived flag, is appended at the end of the target group's
// order, and its prerequisites are cleared unless the same patch supplies new
// ones valid in the target group (prerequisites are always same-group). The
// target group must exist and be active. Archived toggles the reversible
// archive flag, so editing can restore an archived task.
type TaskPatch struct {
	Title             *string
	Description       *string
	Owner             *string
	Status            *string
	Priority          *string
	DueAt             *time.Time
	DueZone           *string
	Recurrence        *string
	RemindBefore      *int
	GroupID           *string
	Archived          *bool
	Prereqs           *[]string
	ExpectedUpdatedAt time.Time
}

// indexer receives index changes in the same transaction as the data change.
type indexer interface {
	save(ctx context.Context, tx *sql.Tx, ref, title, text string) error
	delete(ctx context.Context, tx *sql.Tx, ref string) error
}

// contentIndex adapts the content store: kind "todo", refs "group/<id>" and
// "task/<id>".
type contentIndex struct{ store *content.Store }

func (c contentIndex) save(ctx context.Context, tx *sql.Tx, ref, title, text string) error {
	_, err := content.SaveTx(ctx, tx, content.Item{Kind: Kind, Ref: ref, Title: title}, text, content.Options{})
	return err
}

func (c contentIndex) delete(ctx context.Context, tx *sql.Tx, ref string) error {
	return content.DeleteTx(ctx, tx, Kind, ref)
}

// Options configure a Service.
type Options struct {
	// Content, when set, indexes names and descriptions in the same transaction
	// as each data change. Only active groups and their non-archived tasks are
	// indexed; owner labels and due details are not indexed.
	Content *content.Store
	// Cards, when set, lets the service build the two To-dos chat cards
	// through the generic cards path.
	Cards *cards.Service
	// Zone returns the owner's saved display zone (UTC when none is saved), used
	// for due times that carry no zone of their own.
	Zone func(context.Context) string
	// Remind, when set, is called when a task's reminder time arrives (due
	// time minus RemindBefore), after the sweep has claimed the task with a
	// conditional update. Delivery is at-most-once across a crash (a crash
	// after the claim but before the call loses that nudge) and at-least-once
	// across a hook error (a hook that delivered but returned an error has its
	// claim reset and is retried on the next sweep). It is
	// conversation-independent, so a task-native reminder follows the owner
	// anywhere.
	Remind func(ctx context.Context, t Task) error
	// Now is the clock; tests use it. Defaults to time.Now.
	Now func() time.Time
}

// Service is the To-do store.
type Service struct {
	db      *sql.DB
	index   indexer
	content *content.Store
	search  Searcher
	cards   *cards.Service
	zone    func(context.Context) string
	remind  func(context.Context, Task) error
	now     func() time.Time
	// wmu serializes write transactions in-process, so the store is safe even on
	// a database handle with more than one connection (library does the same).
	wmu sync.Mutex
	// rmu serializes reminder sweeps so one nudge is delivered once.
	rmu sync.Mutex
	// Caps are fields so tests can lower them.
	maxActiveGroups int
	maxTotalGroups  int
	maxTotalTasks   int
}

// New returns a Service on an open, migrated database.
func New(db *sql.DB, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Service{
		db: db, content: opts.Content, cards: opts.Cards, zone: opts.Zone, remind: opts.Remind, now: opts.Now,
		maxActiveGroups: MaxActiveGroups, maxTotalGroups: MaxTotalGroups, maxTotalTasks: MaxTotalTasks,
	}
	if opts.Content != nil {
		s.index = contentIndex{store: opts.Content}
	}
	return s
}

// lockWrite takes the in-process write lock; every mutating method holds it
// for its whole transaction.
func (s *Service) lockWrite() func() {
	s.wmu.Lock()
	return func() { s.wmu.Unlock() }
}

// querier is the query surface shared by *sql.DB and *sql.Tx.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// newID returns a random 32-character lowercase hex id; ids are never reused.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("todos id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// checkID requires the 32-hex id shape.
func checkID(id string) error {
	if len(id) != 32 {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return fmt.Errorf("%w: id", ErrInvalid)
		}
	}
	return nil
}

// stamp formats an instant the way the store keeps timestamps: UTC with a
// fixed-width nanosecond field, so text order is chronological order (SQLite
// compares these TEXT columns as text).
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }

// parseStamp reads a stored timestamp; empty means the zero time.
func parseStamp(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("todos: parse stored time %q: %w", s, err)
	}
	return t, nil
}

// validRunes reports whether s is valid UTF-8 of at most max code points.
func validRunes(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max
}

// validBytes reports whether s is valid UTF-8 of at most max bytes.
func validBytes(s string, max int) bool {
	return utf8.ValidString(s) && len(s) <= max
}

func validStatus(s string) bool {
	switch s {
	case StatusOpen, StatusInProgress, StatusCompleted, StatusCancelled:
		return true
	}
	return false
}

func validPriority(p string) bool {
	switch p {
	case "", PriorityLow, PriorityNormal, PriorityHigh:
		return true
	}
	return false
}

// validRecurrence accepts the empty rule (a one-off task) or a known rule.
func validRecurrence(r string) bool {
	switch r {
	case RecurrenceNone, RecurrenceDaily, RecurrenceWeekly, RecurrenceMonthly:
		return true
	}
	return false
}

// validRemind bounds the reminder offset in minutes.
func validRemind(m int) bool {
	return m >= 0 && m <= MaxRemindBeforeMinutes
}

// validZone accepts an empty zone or a real IANA zone name ("Local" is refused).
func validZone(z string) bool {
	if z == "" {
		return true
	}
	if !validRunes(z, MaxZoneRunes) || z == "Local" {
		return false
	}
	_, err := time.LoadLocation(z)
	return err == nil
}

// likePattern escapes LIKE wildcards so a search query matches literally and
// case-insensitively (SQLite LIKE is ASCII-case-insensitive).
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// normalize validates a list query and fills its defaults.
func (q *ListQuery) normalize() error {
	if q.Archived == "" {
		q.Archived = ActiveOnly
	}
	switch q.Archived {
	case ActiveOnly, ArchivedOnly, All:
	default:
		return fmt.Errorf("%w: archived filter", ErrInvalid)
	}
	if q.Status != "" && !validStatus(q.Status) {
		return fmt.Errorf("%w: status filter", ErrInvalid)
	}
	if q.Priority != "" && !validPriority(q.Priority) {
		return fmt.Errorf("%w: priority filter", ErrInvalid)
	}
	if q.Owner != "" && !validRunes(q.Owner, MaxOwnerRunes) {
		return fmt.Errorf("%w: owner filter", ErrInvalid)
	}
	if q.Limit == 0 {
		q.Limit = MaxLimit
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		return fmt.Errorf("%w: limit must be 1..%d", ErrInvalid, MaxLimit)
	}
	if q.Offset < 0 || q.Offset > MaxOffset {
		return fmt.Errorf("%w: offset must be 0..%d", ErrInvalid, MaxOffset)
	}
	if !validRunes(q.Query, MaxQueryRunes) {
		return fmt.Errorf("%w: query", ErrInvalid)
	}
	return nil
}

// archivedWhere maps the filter to a SQL predicate on the archived column.
func archivedWhere(col string, f ArchivedFilter) string {
	switch f {
	case ArchivedOnly:
		return col + " = 1"
	case All:
		return "1=1"
	default:
		return col + " = 0"
	}
}

// groupRef and taskRef are the content-store refs of one row.
func groupRef(id string) string { return "group/" + id }
func taskRef(id string) string  { return "task/" + id }

// indexSaveGroup writes the group's index entry; a nil indexer is a no-op.
func (s *Service) indexSaveGroup(ctx context.Context, tx *sql.Tx, id, name, description string) error {
	if s.index == nil {
		return nil
	}
	return s.index.save(ctx, tx, groupRef(id), name, name+"\n\n"+description)
}

// indexDeleteGroup removes the group's index entry.
func (s *Service) indexDeleteGroup(ctx context.Context, tx *sql.Tx, id string) error {
	if s.index == nil {
		return nil
	}
	return s.index.delete(ctx, tx, groupRef(id))
}

// indexSaveTask writes the task's index entry.
func (s *Service) indexSaveTask(ctx context.Context, tx *sql.Tx, id, title, description string) error {
	if s.index == nil {
		return nil
	}
	return s.index.save(ctx, tx, taskRef(id), title, title+"\n\n"+description)
}

// indexDeleteTask removes the task's index entry.
func (s *Service) indexDeleteTask(ctx context.Context, tx *sql.Tx, id string) error {
	if s.index == nil {
		return nil
	}
	return s.index.delete(ctx, tx, taskRef(id))
}
