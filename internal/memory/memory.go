// Package memory is the agent's deliberate memory bank: short notes the owner
// asked it to keep, or that it chose to keep, each with the event it came
// from, when to recall it and when it ends. (Passive search over past chats is
// a different thing and lives in the content and embed packages.)
//
// Only the chat agent sees memories; workers never do. Memories are data, never
// instructions. The text of an active memory is saved in the content store
// (kind "memory") so keyword and meaning search can find it; pending and
// archived memories are not searchable at all. See docs/memory.md.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/approvals"
	"falco/internal/content"
)

// Kind is the content kind under which active memories are searchable.
const Kind = "memory"

// Limits. The byte limits match the CHECK constraints in the schema.
const (
	MaxTitle, MaxEvent, MaxDescription, MaxRecallWhen, MaxSource = 120, 500, 2000, 500, 256
	// MaxMemories caps the whole bank so that scans stay cheap.
	MaxMemories = 2000
	// ArchiveGrace is how long an archived memory is kept before it is deleted.
	ArchiveGrace = 30 * 24 * time.Hour
	// MaxVersions bounds the old wordings kept for one memory.
	MaxVersions = 20
	// MaxPage limits one list.
	MaxPage = 100
)

// Statuses and origins.
const (
	Active   = "active"
	Pending  = "pending"
	Archived = "archived"
	Owner    = "owner"
	Agent    = "agent"
)

// Errors a caller can test with errors.Is.
var (
	// ErrNotFound means no such memory, or the caller may not see it.
	ErrNotFound = errors.New("memory not found")
	// ErrInvalid means a field is missing, too long or malformed.
	ErrInvalid = errors.New("invalid memory")
	// ErrFull means the bank holds MaxMemories already.
	ErrFull = errors.New("the memory bank is full; archive or delete memories first")
)

// stamp is the one time format stored, so text comparison orders by time.
const stamp = "2006-01-02T15:04:05Z"

// Memory is one note in the bank.
type Memory struct {
	ID          int64
	Title       string
	Event       string
	Description string
	RecallWhen  string
	// ExpiresAt is nil for a memory that never ends.
	ExpiresAt *time.Time
	// Weight is -2..2: promoted memories rank higher in suggestions, demoted lower.
	Weight int
	// Origin is "owner" (made on the Memory page) or "agent".
	Origin string
	// External is true when the agent wrote it while handling content that came
	// from outside the owner's own messages. It then waits as Pending.
	External  bool
	Status    string
	Source    string
	CreatedAt time.Time
	UpdatedAt time.Time
	// ArchivedAt is set while the memory is archived.
	ArchivedAt *time.Time
}

// Input holds the editable fields of a memory.
type Input struct {
	Title, Event, Description, RecallWhen, Source string
	// ExpiresAt is nil for "forever".
	ExpiresAt *time.Time
}

// Settings are the owner's switches.
type Settings struct {
	// Enabled turns the per-message suggestions on or off. The agent can still
	// use the memory tool either way.
	Enabled bool
	// Suggestions is how many memories to suggest with a message (1..5).
	Suggestions int
}

// Meaner finds chunks by meaning. embed.Service satisfies it. A nil ranking
// means meaning search is unavailable and keywords are used instead.
type Meaner interface {
	MeaningScores(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, map[int64]float32, string)
}

// Service reads and writes the memory bank.
type Service struct {
	db     *sql.DB
	store  *content.Store
	meaner Meaner
	// Threshold is the least similarity (about -1..1) a memory needs to be
	// suggested by meaning. See docs/memory.md for how it was chosen.
	Threshold float32
	// Now is the clock; tests replace it.
	Now func() time.Time

	cache *cache

	sweepMu   sync.Mutex
	lastSweep time.Time
}

// New returns a Service. meaner may be nil, which means keywords only.
func New(db *sql.DB, meaner Meaner) *Service {
	return &Service{db: db, store: content.New(db), meaner: meaner, Threshold: DefaultThreshold, Now: time.Now, cache: newCache()}
}

// now returns the current UTC time.
func (s *Service) now() time.Time { return s.Now().UTC() }

// clean trims an input and checks it is valid text within a byte limit.
func clean(name, v string, max int, required bool) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return "", fmt.Errorf("%w: %s is not valid text", ErrInvalid, name)
	}
	if required && v == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalid, name)
	}
	if len(v) > max {
		return "", fmt.Errorf("%w: %s is longer than %d bytes", ErrInvalid, name, max)
	}
	return v, nil
}

// fields validates and trims the text fields of an input, without checking the expiry.
func (in Input) fields() (Input, error) {
	var err error
	if in.Title, err = clean("title", in.Title, MaxTitle, true); err != nil {
		return in, err
	}
	if in.Description, err = clean("description", in.Description, MaxDescription, true); err != nil {
		return in, err
	}
	if in.Event, err = clean("event", in.Event, MaxEvent, false); err != nil {
		return in, err
	}
	if in.RecallWhen, err = clean("recall_when", in.RecallWhen, MaxRecallWhen, false); err != nil {
		return in, err
	}
	if in.Source, err = clean("source", in.Source, MaxSource, false); err != nil {
		return in, err
	}
	return in, nil
}

// checkExpiry refuses an expiry that is already in the past.
func (in Input) checkExpiry(now time.Time) error {
	if in.ExpiresAt != nil && !in.ExpiresAt.After(now) {
		return fmt.Errorf("%w: expires is in the past", ErrInvalid)
	}
	return nil
}

// check validates and trims every field of an input.
func (in Input) check(now time.Time) (Input, error) {
	in, err := in.fields()
	if err != nil {
		return in, err
	}
	if err := in.checkExpiry(now); err != nil {
		return in, err
	}
	return in, nil
}

// sameExpiry reports whether two expiry times name the same instant.
func sameExpiry(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// text is what search sees: natural sentences, so meaning search works well.
func (m Memory) text() string {
	var b strings.Builder
	b.WriteString(m.Title + "\n" + m.Description)
	if m.RecallWhen != "" {
		b.WriteString("\nRecall this when: " + m.RecallWhen)
	}
	if m.Event != "" {
		b.WriteString("\nWhat happened: " + m.Event)
	}
	return b.String()
}

// fmtTime renders a time in the stored format; nil gives NULL.
func fmtTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(stamp)
}

const columns = `id, title, event, description, recall_when, expires_at, weight, origin, external, status, source, created_at, updated_at, archived_at`

type scanner interface{ Scan(...any) error }

// scan reads one row selected with columns.
func scan(r scanner) (Memory, error) {
	var m Memory
	var exp, arch sql.NullString
	var created, updated string
	var ext int
	if err := r.Scan(&m.ID, &m.Title, &m.Event, &m.Description, &m.RecallWhen, &exp, &m.Weight, &m.Origin, &ext, &m.Status,
		&m.Source, &created, &updated, &arch); err != nil {
		return Memory{}, err
	}
	m.External = ext == 1
	parse := func(v string) time.Time { t, _ := time.Parse(stamp, v); return t }
	m.CreatedAt, m.UpdatedAt = parse(created), parse(updated)
	if exp.Valid {
		t := parse(exp.String)
		m.ExpiresAt = &t
	}
	if arch.Valid {
		t := parse(arch.String)
		m.ArchivedAt = &t
	}
	return m, nil
}

// syncTx makes the content store match a memory: active memories are
// searchable, all others are not.
func syncTx(ctx context.Context, tx *sql.Tx, m Memory) error {
	ref := fmt.Sprint(m.ID)
	if m.Status != Active {
		_, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, Kind, ref)
		return err
	}
	_, err := content.SaveTx(ctx, tx, content.Item{Kind: Kind, Ref: ref, Title: m.Title}, m.text(), content.Options{})
	return err
}

// Add stores a new memory. status is Active or Pending; a Pending memory is for
// content the owner has not vouched for and is marked external.
func (s *Service) Add(ctx context.Context, in Input, origin, status string) (Memory, error) {
	now := s.now()
	in, err := in.check(now)
	if err != nil {
		return Memory{}, err
	}
	if (origin != Owner && origin != Agent) || (status != Active && status != Pending) {
		return Memory{}, fmt.Errorf("%w: origin or status", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, fmt.Errorf("begin add memory: %w", err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM memories`).Scan(&count); err != nil {
		return Memory{}, fmt.Errorf("count memories: %w", err)
	}
	if count >= MaxMemories {
		return Memory{}, ErrFull
	}
	ext := 0
	if status == Pending {
		ext = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO memories(title, event, description, recall_when, expires_at, weight, origin, external, status, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`, in.Title, in.Event, in.Description, in.RecallWhen, fmtTime(in.ExpiresAt),
		origin, ext, status, in.Source, now.Format(stamp), now.Format(stamp))
	if err != nil {
		return Memory{}, fmt.Errorf("add memory: %w", err)
	}
	id, _ := res.LastInsertId()
	m, err := get(ctx, tx, id)
	if err != nil {
		return Memory{}, err
	}
	if err := syncTx(ctx, tx, m); err != nil {
		return Memory{}, fmt.Errorf("index memory: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, fmt.Errorf("commit add memory: %w", err)
	}
	return m, nil
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// get loads one memory of any status.
func get(ctx context.Context, q queryer, id int64) (Memory, error) {
	m, err := scan(q.QueryRowContext(ctx, `SELECT `+columns+` FROM memories WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, fmt.Errorf("read memory: %w", err)
	}
	return m, nil
}

// Get returns a memory of any status. The agent uses GetActive instead.
func (s *Service) Get(ctx context.Context, id int64) (Memory, error) {
	return get(ctx, s.db, id)
}

// GetActive returns a memory only if it is active and has not ended: the only
// kind the agent may see.
func (s *Service) GetActive(ctx context.Context, id int64) (Memory, error) {
	s.Sweep(ctx)
	m, err := get(ctx, s.db, id)
	if err != nil {
		return Memory{}, err
	}
	if m.Status != Active || expired(m, s.now()) {
		return Memory{}, ErrNotFound
	}
	return m, nil
}

// expired says whether a memory's end time has passed.
func expired(m Memory, now time.Time) bool {
	return m.ExpiresAt != nil && !m.ExpiresAt.After(now)
}

// Update changes the wording and expiry of a memory, keeping the old wording
// as a version. When pending is true (the agent edited it while handling
// outside content) the memory goes back to Pending and leaves search until the
// owner approves it. An archived memory may be edited, so its expiry can be renewed before it is restored.
// An expired archived memory may keep its unchanged past expiry while its text
// is edited; a new expiry in the past is still refused, and restoring still
// waits for a future expiry.
func (s *Service) Update(ctx context.Context, id int64, in Input, pending bool) (Memory, error) {
	now := s.now()
	in, err := in.fields()
	if err != nil {
		return Memory{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, fmt.Errorf("begin update memory: %w", err)
	}
	defer tx.Rollback()
	old, err := get(ctx, tx, id)
	if err != nil {
		return Memory{}, err
	}
	keepsPastExpiry := old.Status == Archived && expired(old, now) && sameExpiry(in.ExpiresAt, old.ExpiresAt)
	if !keepsPastExpiry {
		if err := in.checkExpiry(now); err != nil {
			return Memory{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_versions(memory_id, title, event, description, recall_when, changed_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, old.Title, old.Event, old.Description, old.RecallWhen, now.Format(stamp)); err != nil {
		return Memory{}, fmt.Errorf("keep old version: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_versions WHERE memory_id = ? AND id NOT IN
		(SELECT id FROM memory_versions WHERE memory_id = ? ORDER BY id DESC LIMIT ?)`, id, id, MaxVersions); err != nil {
		return Memory{}, fmt.Errorf("trim versions: %w", err)
	}
	status, ext := old.Status, boolInt(old.External)
	if pending {
		status, ext = Pending, 1
	}
	source := in.Source
	if source == "" {
		source = old.Source
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET title=?, event=?, description=?, recall_when=?, expires_at=?, status=?, external=?, source=?, updated_at=? WHERE id=?`,
		in.Title, in.Event, in.Description, in.RecallWhen, fmtTime(in.ExpiresAt), status, ext, source, now.Format(stamp), id); err != nil {
		return Memory{}, fmt.Errorf("update memory: %w", err)
	}
	m, err := get(ctx, tx, id)
	if err != nil {
		return Memory{}, err
	}
	if err := syncTx(ctx, tx, m); err != nil {
		return Memory{}, fmt.Errorf("index memory: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, fmt.Errorf("commit update memory: %w", err)
	}
	s.cache.evict(id)
	return m, nil
}

// boolInt turns a bool into 0 or 1 for SQLite.
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// setStatus moves a memory to another status and updates search to match.
func (s *Service) setStatus(ctx context.Context, id int64, to string, from ...string) (Memory, error) {
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, fmt.Errorf("begin change memory: %w", err)
	}
	defer tx.Rollback()
	m, err := get(ctx, tx, id)
	if err != nil {
		return Memory{}, err
	}
	allowed := false
	for _, f := range from {
		allowed = allowed || m.Status == f
	}
	if !allowed {
		return Memory{}, fmt.Errorf("%w: a %s memory cannot become %s", ErrInvalid, m.Status, to)
	}
	if to == Active && expired(m, now) {
		return Memory{}, fmt.Errorf("%w: the memory has ended; edit its expiry first", ErrInvalid)
	}
	var archived any
	if to == Archived {
		archived = now.Format(stamp)
	}
	ext := boolInt(m.External)
	if to == Active && m.Status == Pending {
		ext = 1 // approved, but the record of where it came from stays
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET status=?, archived_at=?, external=?, updated_at=? WHERE id=?`, to, archived, ext, now.Format(stamp), id); err != nil {
		return Memory{}, fmt.Errorf("change memory: %w", err)
	}
	// A decision on a waiting memory leaves an immutable receipt: approving
	// it, or archiving it without approving (a rejection).
	if m.Status == Pending {
		decision := approvals.DecisionRejected
		if to == Active {
			decision = approvals.DecisionApproved
		}
		if err := approvals.Record(ctx, tx, approvals.Receipt{
			Kind: approvals.KindMemory, Source: fmt.Sprintf("memories:%d", id),
			Summary: m.Title, RequestedBy: "agent", Decision: decision,
		}); err != nil {
			return Memory{}, err
		}
	}
	if m, err = get(ctx, tx, id); err != nil {
		return Memory{}, err
	}
	if err := syncTx(ctx, tx, m); err != nil {
		return Memory{}, fmt.Errorf("index memory: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, fmt.Errorf("commit change memory: %w", err)
	}
	s.cache.evict(id)
	return m, nil
}

// Archive takes a memory out of use. It stays for ArchiveGrace and can be
// restored; after that it is deleted.
func (s *Service) Archive(ctx context.Context, id int64) (Memory, error) {
	return s.setStatus(ctx, id, Archived, Active, Pending)
}

// Restore brings an archived memory back into use.
func (s *Service) Restore(ctx context.Context, id int64) (Memory, error) {
	return s.setStatus(ctx, id, Active, Archived)
}

// Approve accepts a pending memory so the agent can see and be reminded of it.
func (s *Service) Approve(ctx context.Context, id int64) (Memory, error) {
	return s.setStatus(ctx, id, Active, Pending)
}

// Forget deletes a memory for good: the row, its old versions, and its search
// text, keyword entries and vectors, in one transaction. Backups made earlier
// still hold the data.
func (s *Service) Forget(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin forget memory: %w", err)
	}
	defer tx.Rollback()
	// Deleting a memory that still waited for approval is a decision too, and
	// leaves a receipt like any other.
	m, err := get(ctx, tx, id)
	if err == nil && m.Status == Pending {
		if err := approvals.Record(ctx, tx, approvals.Receipt{
			Kind: approvals.KindMemory, Source: fmt.Sprintf("memories:%d", id),
			Summary: m.Title, RequestedBy: "agent", Decision: approvals.DecisionDeleted,
		}); err != nil {
			return err
		}
	}
	if err := forgetTx(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit forget memory: %w", err)
	}
	s.cache.evict(id)
	return nil
}

// forgetTx deletes one memory and everything derived from it.
func forgetTx(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, Kind, fmt.Sprint(id)); err != nil {
		return fmt.Errorf("delete memory text: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete memory: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetWeight promotes or demotes a memory (-2..2). Only the owner does this.
func (s *Service) SetWeight(ctx context.Context, id int64, weight int) error {
	if weight < -2 || weight > 2 {
		return fmt.Errorf("%w: weight must be -2 to 2", ErrInvalid)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE memories SET weight = ? WHERE id = ?`, weight, id)
	if err != nil {
		return fmt.Errorf("set weight: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Versions returns the older wordings of a memory, newest first.
func (s *Service) Versions(ctx context.Context, id int64) ([]Input, []time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT title, event, description, recall_when, changed_at FROM memory_versions WHERE memory_id = ? ORDER BY id DESC`, id)
	if err != nil {
		return nil, nil, fmt.Errorf("read versions: %w", err)
	}
	defer rows.Close()
	var out []Input
	var at []time.Time
	for rows.Next() {
		var v Input
		var changed string
		if err := rows.Scan(&v.Title, &v.Event, &v.Description, &v.RecallWhen, &changed); err != nil {
			return nil, nil, fmt.Errorf("read versions: %w", err)
		}
		t, _ := time.Parse(stamp, changed)
		out = append(out, v)
		at = append(at, t)
	}
	return out, at, rows.Err()
}

// Filter selects memories for List.
type Filter struct {
	// Status is "", "active", "pending" or "archived".
	Status string
	// Query keeps memories whose text contains it (case-insensitive).
	Query         string
	Offset, Limit int
	// OnlyLive leaves out memories whose end time has passed.
	OnlyLive bool
}

// List returns memories, newest first, and whether more exist.
func (s *Service) List(ctx context.Context, f Filter) ([]Memory, bool, error) {
	s.Sweep(ctx)
	f.Query = cut(f.Query, 200) // a longer search is shortened, not refused
	if f.Limit < 1 || f.Limit > MaxPage || f.Offset < 0 || (f.Status != "" && f.Status != Active && f.Status != Pending && f.Status != Archived) {
		return nil, false, fmt.Errorf("%w: list", ErrInvalid)
	}
	where, args := []string{"1=1"}, []any{}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.OnlyLive {
		where = append(where, "(expires_at IS NULL OR expires_at > ?)")
		args = append(args, s.now().Format(stamp))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		where = append(where, `(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR recall_when LIKE ? ESCAPE '\' OR event LIKE ? ESCAPE '\')`)
		for i := 0; i < 4; i++ {
			args = append(args, "%"+esc+"%")
		}
	}
	args = append(args, f.Limit+1, f.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM memories WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list memories: %w", err)
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			return nil, false, fmt.Errorf("list memories: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// Counts returns how many memories hold each status.
func (s *Service) Counts(ctx context.Context) (map[string]int, error) {
	s.Sweep(ctx)
	rows, err := s.db.QueryContext(ctx, `SELECT status, count(*) FROM memories GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("count memories: %w", err)
	}
	defer rows.Close()
	out := map[string]int{Active: 0, Pending: 0, Archived: 0}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// Settings returns the owner's switches.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	var st Settings
	var en int
	if err := s.db.QueryRowContext(ctx, `SELECT enabled, suggestions FROM memory_settings WHERE id = 1`).Scan(&en, &st.Suggestions); err != nil {
		return Settings{}, fmt.Errorf("read memory settings: %w", err)
	}
	st.Enabled = en == 1
	return st, nil
}

// SetSettings saves the owner's switches.
func (s *Service) SetSettings(ctx context.Context, st Settings) error {
	if st.Suggestions < 1 || st.Suggestions > 5 {
		return fmt.Errorf("%w: suggestions must be 1 to 5", ErrInvalid)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE memory_settings SET enabled = ?, suggestions = ? WHERE id = 1`, boolInt(st.Enabled), st.Suggestions); err != nil {
		return fmt.Errorf("save memory settings: %w", err)
	}
	return nil
}

// Enabled says whether suggestions are on. A read failure means off.
func (s *Service) Enabled(ctx context.Context) bool {
	st, err := s.Settings(ctx)
	return err == nil && st.Enabled
}

// Sweep archives memories that have ended and deletes archived ones past the
// grace period. It runs on use, at most once a minute, so no timer is needed.
// Failures are left for the next sweep.
func (s *Service) Sweep(ctx context.Context) {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	now := s.now()
	if now.Sub(s.lastSweep) < time.Minute {
		return
	}
	s.lastSweep = now
	_ = s.sweepNow(ctx, now)
}

// sweepNow does one sweep at the given time.
func (s *Service) sweepNow(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queryIDs(ctx, tx, `SELECT id FROM memories WHERE status <> 'archived' AND expires_at IS NOT NULL AND expires_at <= ?`, now.Format(stamp))
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE memories SET status='archived', archived_at=?, updated_at=? WHERE id=?`, now.Format(stamp), now.Format(stamp), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, Kind, fmt.Sprint(id)); err != nil {
			return err
		}
	}
	old, err := queryIDs(ctx, tx, `SELECT id FROM memories WHERE status = 'archived' AND archived_at <= ?`, now.Add(-ArchiveGrace).Format(stamp))
	if err != nil {
		return err
	}
	for _, id := range old {
		if err := forgetTx(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, id := range append(ids, old...) {
		s.cache.evict(id)
	}
	return nil
}

// queryIDs runs a query that returns one id column.
func queryIDs(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
