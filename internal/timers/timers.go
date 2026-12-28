// Package timers is Falco's scheduling service. It stores things to do later
// and does them on time: a free-text reminder that opens a fresh Back Office
// chat, or an operation of a plugin instance (for example sending a message).
//
// Plugins never write to the timer table. A plugin only marks an action as
// "schedulable" in its metadata; the adapter answers whether an operation may
// be scheduled and performs it when the time comes. At that moment the adapter
// re-checks everything (instance enabled, access level, contacts), so a timer
// can never do more than the plugin could do right then.
//
// Every fire opens a fresh chat through the Trigger hook — in the running app
// a chat in the Back Office workspace — holding what happened, and wakes the
// agent there. Scheduled actions still execute directly at fire time; the chat
// records their outcome.
//
// Safety rules:
//   - A timer runs at most once per occurrence. It is claimed atomically before
//     it runs, so two loops cannot both run it.
//   - If the outcome is unknown (a crash, or the adapter says "uncertain"), the
//     timer stops and the user is told. It is never retried automatically.
//   - A timer that is late by more than the grace period is not run at a
//     surprising time: within 30 days it is offered for review in a fresh Back
//     Office chat, whether or not its originating chat still exists, and the
//     agent runs it or discards it; otherwise it is discarded as missed.
//   - The number of pending timers and the shortest repeat interval are capped.
package timers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "time/tzdata"
)

// Limits.
const (
	MaxPending   = 100
	MinEvery     = 5 * time.Minute
	MaxHorizon   = 366 * 24 * time.Hour
	MaxArgsBytes = 64 << 10
	MaxTitle     = 200
	MaxText      = 2000
	// DefaultGrace is how late a timer may run before it counts as late.
	DefaultGrace = 10 * time.Minute
	// MaxLate is how late a timer may be and still be offered to the agent for
	// review; older ones are discarded as missed.
	MaxLate    = 30 * 24 * time.Hour
	sweepEvery = 30 * time.Second
	dueBatch   = 20
)

// Statuses.
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusUncertain = "uncertain"
	StatusMissed    = "missed"
	StatusCancelled = "cancelled"
	// StatusReview marks a timer that came due while Falco could not run it and
	// is waiting for the agent to run it (RunReview) or discard it (DiscardReview).
	StatusReview = "review"
)

// Errors.
var (
	ErrInvalid            = errors.New("timers: invalid timer")
	ErrTooMany            = errors.New("timers: too many pending timers")
	ErrNotFound           = errors.New("timers: not found")
	ErrLocalTimeGap       = errors.New("timers: local time does not exist")
	ErrLocalTimeAmbiguous = errors.New("timers: local time is ambiguous")
	ErrLocalTimeRange     = errors.New("timers: local time must be in the future and within 366 days")
	ErrNotInReview        = errors.New("timers: timer is not waiting for review")
)

// Performer runs a plugin operation for a timer. The adapter implements it and
// repeats its own safety checks. An error that satisfies IsUncertain marks the
// timer uncertain instead of failed.
type Performer interface {
	Perform(ctx context.Context, instanceID, op string, args []byte, key string) (string, error)
	Schedulable(ctx context.Context, instanceID, op string) bool
}

// Prepared holds validated arguments and optional adapter-owned snapshots.
// Save runs inside the timer insert transaction, so neither can survive alone.
type Prepared struct {
	Args []byte
	Save func(context.Context, *sql.Tx, int64) error
}

// Preparer lets an adapter pin deferred data before a timer is accepted.
type Preparer interface {
	Prepare(context.Context, string, string, []byte) (Prepared, error)
}

// FailureClassifier maps adapter errors to bounded, public-safe reason codes.
type FailureClassifier interface {
	TimerFailure(error) FailureReason
}

// OutcomeReporter exposes adapter-owned outcomes without exposing plugin output.
type OutcomeReporter interface {
	TracksTimerOutcome(operation string) bool
	TimerOutcome(context.Context, string, Occurrence) (Outcome, error)
}

// Outcome identifies one bounded delivery state and its associated message.
type Outcome struct {
	State     OutcomeState
	MessageID int64
}

// OutcomeState is an adapter-neutral, allow-listed occurrence outcome.
type OutcomeState string

const (
	OutcomeSent      OutcomeState = "sent"
	OutcomeHeld      OutcomeState = "held"
	OutcomeFailed    OutcomeState = "failed"
	OutcomeUncertain OutcomeState = "uncertain"
	OutcomeMissed    OutcomeState = "missed"
)

// FailureReason is an allow-listed diagnostic, never provider or plugin text.
type FailureReason string

const (
	FailureUnknown               FailureReason = "unknown"
	FailureAccount               FailureReason = "account"
	FailureApproval              FailureReason = "approval"
	FailureRecipient             FailureReason = "recipient"
	FailureAttachment            FailureReason = "attachment_missing"
	FailureAttachmentChange      FailureReason = "attachment_changed"
	FailureAttachmentUnsupported FailureReason = "attachment_unsupported"
	FailureAttachmentLimit       FailureReason = "attachment_limit"
	FailureRejected              FailureReason = "rejected"
	FailureUncertain             FailureReason = "uncertain"
	FailureMissed                FailureReason = "missed"
)

// SafeFailureReason rejects historical details and unrecognized adapter values.
func SafeFailureReason(reason FailureReason) FailureReason {
	switch reason {
	case FailureAccount, FailureApproval, FailureRecipient, FailureAttachment,
		FailureAttachmentChange, FailureAttachmentUnsupported, FailureAttachmentLimit, FailureRejected, FailureUncertain, FailureMissed:
		return reason
	default:
		return FailureUnknown
	}
}

type occurrenceKey struct{}

// Occurrence identifies the persisted timer and the run time that was claimed.
type Occurrence struct {
	ID    int64
	RunAt string
}

// TimerID identifies the currently executing persisted timer, or zero otherwise.
func TimerID(ctx context.Context) int64 {
	return TimerOccurrence(ctx).ID
}

// TimerOccurrence returns the trusted claimed timer occurrence, if one exists.
func TimerOccurrence(ctx context.Context) Occurrence {
	occurrence, _ := ctx.Value(occurrenceKey{}).(Occurrence)
	return occurrence
}

// Options configure a Service.
type Options struct {
	// Trigger opens a fresh chat for one fire — in the running app a chat in
	// the Back Office workspace — holding text as its event message, inside
	// tx, and returns the new chat id. The caller commits tx and then wakes
	// the chat through Wake, so the chat and the timer state that caused it
	// commit or fail together. It may be nil, in which case fires are only
	// visible in the timer list.
	Trigger func(ctx context.Context, tx *sql.Tx, title, text string) (string, error)
	// Wake starts an idle conversation after a durable outcome reaches its inbox.
	Wake func(conversationID string)
	// IsUncertain reports whether an error means "outcome unknown".
	IsUncertain func(err error) bool
	// Now and Grace exist for tests.
	Now   func() time.Time
	Grace time.Duration
}

// Timer is one stored timer.
type Timer struct {
	ID             int64           `json:"id"`
	InstanceID     string          `json:"instance_id,omitempty"`
	ConversationID string          `json:"-"`
	Operation      string          `json:"operation"`
	Args           json.RawMessage `json:"args,omitempty"`
	Title          string          `json:"title"`
	RunAt          string          `json:"run_at"`
	LocalTime      string          `json:"local_time,omitempty"`
	TimeZone       string          `json:"time_zone,omitempty"`
	EverySeconds   int             `json:"every_seconds,omitempty"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	Detail         string          `json:"detail,omitempty"`
	ReviewDecision string          `json:"review_decision,omitempty"`
	CreatedBy      string          `json:"created_by"`
}

// Service stores and runs timers.
type Service struct {
	db   *sql.DB
	perf Performer
	opts Options
	kick chan struct{}
	mu   sync.Mutex // serialises claim-and-run of due timers
}

// New creates a Service. perf may be nil when no adapter can be scheduled;
// only reminders work then.
func New(db *sql.DB, perf Performer, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Grace <= 0 {
		opts.Grace = DefaultGrace
	}
	return &Service{db: db, perf: perf, opts: opts, kick: make(chan struct{}, 1)}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// LocalTimeResolution contains the instant chosen for a wall-clock time and
// every instant represented by that time in its IANA zone.
type LocalTimeResolution struct {
	LocalTime  string
	TimeZone   string
	Fold       string
	RunAt      time.Time
	Candidates []time.Time
}

// ResolveLocalTime resolves a strict local date and minute in an IANA zone.
// An empty zone means UTC. Repeated wall times require the caller to choose
// "first" or "second"; missing wall times during a clock change are rejected.
func ResolveLocalTime(localText, zoneName, fold string, now time.Time) (LocalTimeResolution, error) {
	const layout = "2006-01-02T15:04"
	if zoneName == "" {
		zoneName = "UTC"
	}
	result := LocalTimeResolution{LocalTime: localText, TimeZone: zoneName, Fold: fold}
	if fold != "" && fold != "first" && fold != "second" {
		return result, fmt.Errorf("%w: fold must be first or second", ErrInvalid)
	}
	if zoneName == "Local" {
		return result, fmt.Errorf("%w: time_zone must be an IANA time zone", ErrInvalid)
	}
	loc, err := time.LoadLocation(zoneName)
	if err != nil {
		return result, fmt.Errorf("%w: unknown IANA time zone %q", ErrInvalid, zoneName)
	}
	wall, err := time.Parse(layout, localText)
	if err != nil || wall.Format(layout) != localText {
		return result, fmt.Errorf("%w: local_time must use YYYY-MM-DDTHH:MM", ErrInvalid)
	}

	// Candidate UTC instants are the wall-clock fields interpreted as UTC,
	// shifted by each zone offset around that date. Reconstructing the fields
	// filters offsets that do not actually apply at the candidate instant.
	offsets := make(map[int]struct{})
	limit := wall.Add(72 * time.Hour)
	for probe := wall.Add(-72 * time.Hour); !probe.After(limit); {
		local := probe.In(loc)
		_, offset := local.Zone()
		offsets[offset] = struct{}{}
		_, end := local.ZoneBounds()
		if end.IsZero() || end.After(limit) {
			break
		}
		if !end.After(probe) {
			return result, fmt.Errorf("%w: invalid time zone transitions", ErrInvalid)
		}
		probe = end
	}
	for offset := range offsets {
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		local := candidate.In(loc)
		if local.Format(layout) == localText {
			result.Candidates = append(result.Candidates, local)
		}
	}
	sort.Slice(result.Candidates, func(i, j int) bool {
		return result.Candidates[i].Before(result.Candidates[j])
	})
	if len(result.Candidates) == 0 {
		return result, fmt.Errorf("%w: %s in %s", ErrLocalTimeGap, localText, zoneName)
	}
	if len(result.Candidates) > 2 {
		return result, fmt.Errorf("%w: more than two instants match %s in %s", ErrInvalid, localText, zoneName)
	}
	selected := 0
	switch {
	case len(result.Candidates) == 1 && fold != "":
		return result, fmt.Errorf("%w: fold is only valid for an ambiguous local time", ErrInvalid)
	case len(result.Candidates) == 2 && fold == "":
		return result, fmt.Errorf("%w: choose first (%s) or second (%s)",
			ErrLocalTimeAmbiguous, result.Candidates[0].Format(time.RFC3339), result.Candidates[1].Format(time.RFC3339))
	case len(result.Candidates) == 2 && fold == "second":
		selected = 1
	}
	result.RunAt = result.Candidates[selected]
	if !result.RunAt.After(now) || result.RunAt.After(now.Add(MaxHorizon)) {
		return result, ErrLocalTimeRange
	}
	return result, nil
}

// ResolveLocal resolves a wall-clock time against the service clock, keeping
// scheduling validation consistent with Create's future-time checks.
func (s *Service) ResolveLocal(localText, zoneName, fold string) (LocalTimeResolution, error) {
	return ResolveLocalTime(localText, zoneName, fold, s.opts.Now())
}

// Kick makes the loop look at the table again, for example after a new timer.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// CreateInput describes a new timer. InstanceID empty means a reminder whose
// text is in Text; otherwise Operation and Args describe what to run.
type CreateInput struct {
	ConversationID string
	InstanceID     string
	Operation      string
	Args           json.RawMessage
	Text           string
	Title          string
	RunAt          time.Time
	LocalTime      string
	TimeZone       string
	EverySeconds   int
	CreatedBy      string // "agent" or "user"
}

// Create validates and stores a timer.
func (s *Service) Create(ctx context.Context, in CreateInput) (Timer, error) {
	return s.create(ctx, in, 0)
}

// Replace atomically cancels a pending, unlinked timer and creates its replacement.
func (s *Service) Replace(ctx context.Context, id int64, in CreateInput) (Timer, error) {
	if id <= 0 || in.InstanceID == "" || in.EverySeconds != 0 {
		return Timer{}, ErrInvalid
	}
	return s.create(ctx, in, id)
}

// create validates and prepares outside the transaction, then writes one version.
func (s *Service) create(ctx context.Context, in CreateInput, replaceID int64) (Timer, error) {
	now := s.opts.Now()
	if in.CreatedBy != "agent" && in.CreatedBy != "user" {
		return Timer{}, fmt.Errorf("%w: created_by", ErrInvalid)
	}
	title := strings.Join(strings.Fields(in.Title), " ")
	if title == "" || len(title) > MaxTitle || !utf8.ValidString(title) {
		return Timer{}, fmt.Errorf("%w: title is required and limited to %d bytes", ErrInvalid, MaxTitle)
	}
	if in.RunAt.Before(now.Add(-time.Minute)) || in.RunAt.After(now.Add(MaxHorizon)) {
		return Timer{}, fmt.Errorf("%w: the time must be in the future and within a year", ErrInvalid)
	}
	if in.LocalTime != "" || in.TimeZone != "" {
		if in.LocalTime == "" || in.TimeZone == "" || in.TimeZone == "Local" || len(in.TimeZone) > 128 {
			return Timer{}, fmt.Errorf("%w: local time and IANA zone are required together", ErrInvalid)
		}
		if !in.RunAt.After(now) {
			return Timer{}, ErrLocalTimeRange
		}
		loc, err := time.LoadLocation(in.TimeZone)
		if err != nil || in.RunAt.In(loc).Format("2006-01-02T15:04") != in.LocalTime ||
			in.RunAt.In(loc).Second() != 0 || in.RunAt.Nanosecond() != 0 {
			return Timer{}, fmt.Errorf("%w: local time and zone do not match run_at", ErrInvalid)
		}
	}
	if in.EverySeconds != 0 && time.Duration(in.EverySeconds)*time.Second < MinEvery {
		return Timer{}, fmt.Errorf("%w: repeat interval must be at least %d minutes", ErrInvalid, int(MinEvery/time.Minute))
	}
	op, args := in.Operation, string(in.Args)
	var prepared Prepared
	if in.InstanceID == "" {
		if in.ConversationID == "" || strings.TrimSpace(in.Text) == "" || len(in.Text) > MaxText || !utf8.ValidString(in.Text) {
			return Timer{}, fmt.Errorf("%w: a reminder needs a conversation and text up to %d bytes", ErrInvalid, MaxText)
		}
		op = "reminder"
		b, _ := json.Marshal(map[string]string{"text": in.Text})
		args = string(b)
	} else {
		var obj map[string]any
		if len(in.Args) > MaxArgsBytes || json.Unmarshal(in.Args, &obj) != nil || obj == nil {
			return Timer{}, fmt.Errorf("%w: args must be a JSON object up to %d bytes", ErrInvalid, MaxArgsBytes)
		}
		if s.perf == nil || !s.perf.Schedulable(ctx, in.InstanceID, op) {
			return Timer{}, fmt.Errorf("%w: %q cannot be scheduled on this instance", ErrInvalid, op)
		}
		if preparer, ok := s.perf.(Preparer); ok {
			var err error
			prepared, err = preparer.Prepare(ctx, in.InstanceID, op, in.Args)
			if err != nil {
				return Timer{}, err
			}
			if len(prepared.Args) > MaxArgsBytes || json.Unmarshal(prepared.Args, &obj) != nil || obj == nil {
				return Timer{}, fmt.Errorf("%w: prepared arguments exceed the timer limit", ErrInvalid)
			}
			args = string(prepared.Args)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Timer{}, err
	}
	defer tx.Rollback()
	if replaceID != 0 {
		res, err := tx.ExecContext(ctx, `UPDATE timers SET status = 'cancelled', updated_at = ?
			WHERE id = ? AND status = 'pending' AND instance_id IS NOT NULL AND operation = ? AND every_seconds = 0
			AND NOT EXISTS (SELECT 1 FROM channel_messages WHERE timer_id = timers.id)`,
			stamp(s.opts.Now()), replaceID, op)
		if err != nil {
			return Timer{}, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return Timer{}, err
		} else if n != 1 {
			return Timer{}, fmt.Errorf("%w: timer cannot be replaced", ErrNotFound)
		}
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM timers WHERE status = 'pending'`).Scan(&pending); err != nil {
		return Timer{}, err
	}
	if pending >= MaxPending {
		return Timer{}, ErrTooMany
	}
	if in.LocalTime != "" && !in.RunAt.After(s.opts.Now()) {
		return Timer{}, ErrLocalTimeRange
	}
	var inst any
	if in.InstanceID != "" {
		inst = in.InstanceID
	}
	ts := stamp(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO timers(instance_id, conversation_id, operation, args_json, title, run_at, every_seconds, status, attempts, detail, created_by, created_at, updated_at, local_time, time_zone)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', 0, '', ?, ?, ?, ?, ?)`,
		inst, in.ConversationID, op, args, title, stamp(in.RunAt), in.EverySeconds, in.CreatedBy, ts, ts, in.LocalTime, in.TimeZone)
	if err != nil {
		return Timer{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Timer{}, err
	}
	if prepared.Save != nil {
		if err := prepared.Save(ctx, tx, id); err != nil {
			return Timer{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Timer{}, err
	}
	s.Kick()
	return s.Get(ctx, id)
}

const cols = `id, COALESCE(instance_id, ''), conversation_id, operation, args_json, title, run_at, every_seconds, status, attempts, detail, created_by, local_time, time_zone, review_decision`

func scan(sc interface{ Scan(...any) error }) (Timer, error) {
	var t Timer
	var args string
	err := sc.Scan(&t.ID, &t.InstanceID, &t.ConversationID, &t.Operation, &args, &t.Title, &t.RunAt, &t.EverySeconds, &t.Status, &t.Attempts, &t.Detail, &t.CreatedBy, &t.LocalTime, &t.TimeZone, &t.ReviewDecision)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.Args = json.RawMessage(args)
	if t.Detail != "" {
		t.Detail = string(SafeFailureReason(FailureReason(t.Detail)))
	}
	return t, err
}

// Get loads one timer.
func (s *Service) Get(ctx context.Context, id int64) (Timer, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM timers WHERE id = ?`, id))
}

// List returns timers, soonest pending or awaiting review first and then
// recent history. When pendingOnly is set only pending timers are returned.
func (s *Service) List(ctx context.Context, pendingOnly bool, limit int) ([]Timer, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + cols + ` FROM timers`
	if pendingOnly {
		q += ` WHERE status = 'pending'`
	}
	q += ` ORDER BY (status IN ('pending','review')) DESC, CASE WHEN status IN ('pending','review') THEN run_at END ASC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Timer{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Cancel archives a pending or in-review timer. Archiving is the strongest
// action the agent may take; only the owner hard-deletes (Delete).
func (s *Service) Cancel(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE timers SET status = 'cancelled', updated_at = ? WHERE id = ? AND status IN ('pending', 'review')
		AND NOT EXISTS (SELECT 1 FROM channel_messages WHERE timer_id = timers.id AND timer_run_at = timers.run_at)`, stamp(s.opts.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: only pending or in-review timers can be cancelled", ErrNotFound)
	}
	return nil
}

// Delete hard-deletes a timer that is not running, with its outcome history.
// Only the owner may do this; the agent archives instead (Cancel). The
// database foreign keys clear or remove the dependent message rows.
func (s *Service) Delete(ctx context.Context, id int64) error {
	t, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.Status == StatusRunning {
		return fmt.Errorf("%w: a running timer cannot be deleted", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM timer_outcomes WHERE timer_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM timers WHERE id = ? AND status <> 'running'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// Recover marks interrupted actions uncertain without retrying them and
// restores detached review offers without running those timers.
func (s *Service) Recover(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+cols+` FROM timers WHERE status = 'running'`)
	if err != nil {
		return err
	}
	var running []Timer
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			rows.Close()
			return err
		}
		running = append(running, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, t := range running {
		if _, err := tx.ExecContext(ctx, `UPDATE timers SET status='uncertain', detail=?, updated_at=? WHERE id=? AND status='running'`,
			FailureUncertain, stamp(s.opts.Now()), t.ID); err != nil {
			return err
		}
		if s.tracksOutcome(t) {
			if err := queueOutcomeTx(ctx, tx, t, Outcome{State: "uncertain"}); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.recoverReviews(ctx)
	return s.deliverOutcomes(ctx)
}

// Run is the timer loop. It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	_ = s.Recover(ctx)
	for {
		ready := s.fireDue(ctx)
		_ = s.deliverOutcomes(ctx)
		wait := sweepEvery
		var next sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT MIN(run_at) FROM timers WHERE status = 'pending'`).Scan(&next); ready && err == nil && next.Valid {
			if t, err := time.Parse(time.RFC3339, next.String); err == nil {
				if d := t.Sub(s.opts.Now()); d < wait {
					wait = max(d, 0)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-time.After(wait + 10*time.Millisecond):
		}
	}
}

// fireDue claims and runs every timer that is due.
func (s *Service) fireDue(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recoverReviews(ctx)
	for ctx.Err() == nil {
		rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM timers WHERE status = 'pending' AND run_at <= ? ORDER BY run_at, id LIMIT ?`, stamp(s.opts.Now()), dueBatch)
		if err != nil {
			return false
		}
		var due []Timer
		for rows.Next() {
			t, err := scan(rows)
			if err != nil {
				rows.Close()
				return false
			}
			due = append(due, t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false
		}
		if len(due) == 0 {
			return true
		}
		ready := true
		// Try the whole batch, but wait before retrying failed triggers.
		for _, t := range due {
			if !s.fire(ctx, t) {
				ready = false
			}
		}
		if !ready {
			return false
		}
	}
	return true
}

// recoverReviews reopens offers whose chats are gone. A detached reminder
// from an older version is delivered with its text instead of another offer.
// A failed offer waits for another sweep without blocking due timers.
func (s *Service) recoverReviews(ctx context.Context) {
	if s.opts.Trigger == nil {
		return
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM timers WHERE status = 'review'
		AND NOT EXISTS (SELECT 1 FROM conversations WHERE id = timers.conversation_id)
		ORDER BY run_at, id LIMIT ?`, dueBatch)
	if err != nil {
		return
	}
	var detached []Timer
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			rows.Close()
			return
		}
		detached = append(detached, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	now := s.opts.Now()
	for _, t := range detached {
		occurrence, err := time.Parse(time.RFC3339, t.RunAt)
		if err == nil && t.InstanceID == "" {
			if t.EverySeconds > 0 {
				occurrence = lastOccurrence(t, now)
			}
			s.deliverReminder(ctx, t, now, occurrence)
		} else if err == nil {
			s.offerLate(ctx, t, now, occurrence)
		}
	}
}

// fire runs one due timer: checks lateness, then claims it, runs it and records
// the outcome, then schedules the next occurrence of a repeating timer.
func (s *Service) fire(ctx context.Context, t Timer) bool {
	now := s.opts.Now()
	runAt, _ := time.Parse(time.RFC3339, t.RunAt)
	if now.Sub(runAt) > s.opts.Grace {
		return s.late(ctx, t, now)
	}
	if t.InstanceID == "" {
		return s.deliverReminder(ctx, t, now, time.Time{})
	}
	res, err := s.db.ExecContext(ctx, `UPDATE timers SET status = 'running', attempts = attempts + 1, updated_at = ? WHERE id = ? AND status = 'pending' AND run_at = ?`, stamp(now), t.ID, t.RunAt)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return true
	}
	s.runClaimed(ctx, t)
	return true
}

// late delivers a delayed reminder or offers a scheduled action for review
// instead of executing that action at a surprising time.
// Beyond MaxLate a one-shot is marked missed and a repeat skips to its next
// occurrence.
func (s *Service) late(ctx context.Context, t Timer, now time.Time) bool {
	runAt, _ := time.Parse(time.RFC3339, t.RunAt)
	// A repeat offers its most recent elapsed occurrence, and the lateness
	// window is measured against that occurrence, not the first elapsed one.
	occurrence := runAt
	if t.EverySeconds > 0 {
		occurrence = lastOccurrence(t, now)
	}
	if now.Sub(occurrence) > MaxLate {
		return s.discardLate(ctx, t, now)
	}
	if t.InstanceID == "" {
		return s.deliverReminder(ctx, t, now, occurrence)
	}
	return s.offerLate(ctx, t, now, occurrence)
}

// discardLate discards a late timer that is beyond the lateness window, as
// before the review flow existed: a one-shot is marked missed, a repeat skips
// to its next occurrence.
func (s *Service) discardLate(ctx context.Context, t Timer, now time.Time) bool {
	const detail = FailureMissed
	if s.tracksOutcome(t) {
		return s.finishMissed(ctx, t, now)
	}
	if t.EverySeconds > 0 {
		next := nextOccurrence(t, now)
		_, err := s.db.ExecContext(ctx, `UPDATE timers SET run_at = ?, detail = ?, updated_at = ?
			WHERE id = ? AND status = 'pending' AND run_at = ?`, stamp(next), detail, stamp(now), t.ID, t.RunAt)
		return err == nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE timers SET status = 'missed', detail = ?, updated_at = ?
		WHERE id = ? AND status = 'pending' AND run_at = ?`, detail, stamp(now), t.ID, t.RunAt)
	return err == nil
}

// offerLate offers a late timer for review: the status change and the fresh
// Back Office chat holding the offer commit in one transaction, so a restart
// never leaves one without the other. The timer is linked to the offer chat,
// which keeps that chat connected to a surviving object while the timer lives.
// A detached review can be reoffered without changing its occurrence. If the
// chat cannot be created, the timer stays as it was and a later sweep retries.
func (s *Service) offerLate(ctx context.Context, t Timer, now time.Time, occurrence time.Time) bool {
	if s.opts.Trigger == nil {
		return false
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	var res sql.Result
	if t.Status == StatusReview {
		res, err = tx.ExecContext(ctx, `UPDATE timers SET updated_at = ?
			WHERE id = ? AND status = 'review' AND run_at = ?
			AND NOT EXISTS (SELECT 1 FROM conversations WHERE id = timers.conversation_id)`, stamp(now), t.ID, t.RunAt)
	} else if t.EverySeconds > 0 {
		res, err = tx.ExecContext(ctx, `UPDATE timers SET status = 'review', run_at = ?, updated_at = ?
			WHERE id = ? AND status = 'pending' AND run_at = ?`, stamp(occurrence), stamp(now), t.ID, t.RunAt)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE timers SET status = 'review', updated_at = ?
			WHERE id = ? AND status = 'pending' AND run_at = ?`, stamp(now), t.ID, t.RunAt)
	}
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil {
		return false
	} else if n == 0 {
		return true // claimed, cancelled or replaced meanwhile
	}
	chat, err := s.opts.Trigger(ctx, tx, reviewTitle(t), reviewNote(t, occurrence))
	if err != nil {
		return false
	}
	if _, err = tx.ExecContext(ctx, `UPDATE timers SET conversation_id = ? WHERE id = ?`, chat, t.ID); err != nil {
		return false
	}
	if err = tx.Commit(); err != nil {
		return false
	}
	if s.opts.Wake != nil {
		s.opts.Wake(chat)
	}
	return true
}

// reviewNote builds the fixed text that offers a late timer to the agent. The
// title was validated at creation; no adapter or provider text is included.
func reviewNote(t Timer, occurrence time.Time) string {
	due := occurrence.UTC().Format(time.RFC3339)
	if t.EverySeconds > 0 {
		return fmt.Sprintf("[Timer] %q (timer %d) came due while Falco could not run it and repeats; earlier missed occurrences were discarded. The occurrence offered for review was due at %s. Use timer_run to run the most recent missed occurrence now, or timer_discard to drop it; the next occurrence stays scheduled either way. See Timers.", t.Title, t.ID, due)
	}
	return fmt.Sprintf("[Timer] %q (timer %d) came due at %s while Falco could not run it. It is waiting for review: use timer_run to run it now, or timer_discard to drop it. See Timers.", t.Title, t.ID, due)
}

// runClaimed performs an adapter operation already claimed as running,
// records the outcome and schedules the next occurrence of a repeating timer.
// The outcome is recorded even if shutdown cancels ctx.
func (s *Service) runClaimed(ctx context.Context, t Timer) {
	rec := context.WithoutCancel(ctx)
	var runErr error
	if s.perf == nil {
		runErr = errors.New("no adapter can run scheduled operations")
	} else {
		runCtx := context.WithValue(ctx, occurrenceKey{}, Occurrence{ID: t.ID, RunAt: t.RunAt})
		_, runErr = s.perf.Perform(runCtx, t.InstanceID, t.Operation, t.Args, fmt.Sprintf("timer-%d-%s", t.ID, t.RunAt))
	}
	outcome := Outcome{}
	if s.tracksOutcome(t) {
		reporter := s.perf.(OutcomeReporter)
		var err error
		outcome, err = reporter.TimerOutcome(rec, t.InstanceID, Occurrence{ID: t.ID, RunAt: t.RunAt})
		valid := outcome.State == "sent" || outcome.State == "held" ||
			outcome.State == "failed" || outcome.State == "uncertain"
		if (err != nil || !valid || outcome.MessageID < 0) && runErr == nil {
			runErr = errors.New("scheduled action outcome unavailable")
			outcome.State = "uncertain"
			outcome.MessageID = 0
		}
		if outcome.MessageID < 0 {
			outcome.MessageID = 0
		}
	}
	switch {
	case runErr == nil:
		switch outcome.State {
		case "failed":
			s.finish(rec, t, StatusFailed, string(FailureUnknown), outcome)
		case "uncertain":
			s.finish(rec, t, StatusUncertain, string(FailureUncertain), outcome)
		default:
			s.finish(rec, t, StatusDone, "", outcome)
		}
	case s.opts.IsUncertain != nil && s.opts.IsUncertain(runErr) || ctx.Err() != nil:
		outcome.State = "uncertain"
		s.finish(rec, t, StatusUncertain, string(FailureUncertain), outcome)
		if !s.tracksOutcome(t) {
			s.tell(rec, t, "An outcome is uncertain. Check Timers and confirm what happened before taking further action.")
		}
	default:
		if outcome.State == "uncertain" {
			s.finish(rec, t, StatusUncertain, string(FailureUncertain), outcome)
			break
		}
		reason := FailureUnknown
		if classifier, ok := s.perf.(FailureClassifier); ok {
			reason = SafeFailureReason(classifier.TimerFailure(runErr))
		}
		outcome.State = "failed"
		s.finish(rec, t, StatusFailed, string(reason), outcome)
		if !s.tracksOutcome(t) {
			s.tell(rec, t, "A scheduled action failed. Check Timers before creating a new schedule.")
		}
	}
}

// RunReview runs a timer that is waiting for review: the agent decided to
// execute it. A repeating timer runs its most recent elapsed occurrence as of
// now, whenever the agent decides, and then continues with its next future
// occurrence. Legacy reminders already offered for review return their text in
// Args without opening another chat. It returns the timer after the run.
// ErrNotFound and ErrNotInReview only describe a timer that was not claimed.
func (s *Service) RunReview(ctx context.Context, id int64) (Timer, error) {
	now := s.opts.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Timer{}, err
	}
	defer tx.Rollback()
	t, err := scan(tx.QueryRowContext(ctx, `SELECT `+cols+` FROM timers WHERE id = ?`, id))
	if err != nil {
		return Timer{}, err
	}
	if t.Status != StatusReview {
		return Timer{}, ErrNotInReview
	}
	if t.InstanceID == "" {
		return completeReminderReview(ctx, tx, t, now)
	}
	occurrence := t.RunAt
	if t.EverySeconds > 0 {
		occurrence = stamp(lastOccurrence(t, now))
	}
	res, err := tx.ExecContext(ctx, `UPDATE timers SET status = 'running', attempts = attempts + 1, run_at = ?, review_decision = 'run', updated_at = ?
		WHERE id = ? AND status = 'review' AND run_at = ?`, occurrence, stamp(now), t.ID, t.RunAt)
	if err != nil {
		return Timer{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Timer{}, ErrNotInReview
	}
	if err = tx.Commit(); err != nil {
		return Timer{}, err
	}
	t.RunAt = occurrence
	t.Status = StatusRunning
	s.runClaimed(ctx, t)
	finished, err := s.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Timer{}, errors.New("timer was removed after the review was claimed")
	}
	return finished, err
}

// completeReminderReview records delivery to the reviewing chat's tool result
// without opening or waking a second working chat.
func completeReminderReview(ctx context.Context, tx *sql.Tx, t Timer, now time.Time) (Timer, error) {
	status, next := StatusDone, t.RunAt
	if t.EverySeconds > 0 {
		status, next = StatusPending, stamp(nextOccurrence(t, now))
	}
	res, err := tx.ExecContext(ctx, `UPDATE timers SET status=?, run_at=?, attempts=attempts+1,
		detail='', review_decision='run', updated_at=? WHERE id=? AND status='review' AND run_at=?`,
		status, next, stamp(now), t.ID, t.RunAt)
	if err != nil {
		return Timer{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Timer{}, err
	} else if n != 1 {
		return Timer{}, ErrNotInReview
	}
	if err := tx.Commit(); err != nil {
		return Timer{}, err
	}
	t.Status, t.RunAt, t.ReviewDecision, t.Detail = status, next, "run", ""
	t.Attempts++
	return t, nil
}

// DiscardReview discards a timer that is waiting for review: the agent decided
// not to execute it. A one-shot is marked missed; a repeat drops its elapsed
// occurrences and continues with its next future occurrence. A tracked
// occurrence records its missed outcome like any other missed occurrence.
// ErrNotFound and ErrNotInReview only describe a review that was not discarded.
func (s *Service) DiscardReview(ctx context.Context, id int64) error {
	now := s.opts.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t, err := scan(tx.QueryRowContext(ctx, `SELECT `+cols+` FROM timers WHERE id = ?`, id))
	if err != nil {
		return err
	}
	if t.Status != StatusReview {
		return ErrNotInReview
	}
	var res sql.Result
	if t.EverySeconds > 0 {
		next := nextOccurrence(t, now)
		res, err = tx.ExecContext(ctx, `UPDATE timers SET status = 'pending', run_at = ?, detail = ?, review_decision = 'discard', updated_at = ?
			WHERE id = ? AND status = 'review' AND run_at = ?`, stamp(next), FailureMissed, stamp(now), t.ID, t.RunAt)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE timers SET status = 'missed', detail = ?, review_decision = 'discard', updated_at = ?
			WHERE id = ? AND status = 'review' AND run_at = ?`, FailureMissed, stamp(now), t.ID, t.RunAt)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotInReview
	}
	if s.tracksOutcome(t) {
		// The discarded occurrence records its missed outcome; for a repeat it
		// is the most recent elapsed one, matching what RunReview would run.
		discarded := t
		if t.EverySeconds > 0 {
			discarded.RunAt = stamp(lastOccurrence(t, now))
		}
		if err = queueOutcomeTx(ctx, tx, discarded, Outcome{State: "missed"}); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.deliverOutcomes(ctx)
}

// deliverReminder commits the reminder event and timer state together. A late
// reminder carries the delay and its text in one event, with no second step.
func (s *Service) deliverReminder(ctx context.Context, t Timer, now, delayedAt time.Time) bool {
	var a struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(t.Args, &a); err != nil || s.opts.Trigger == nil {
		return false
	}
	status, next := StatusDone, t.RunAt
	if t.EverySeconds > 0 {
		status, next = StatusPending, stamp(nextOccurrence(t, now))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE timers SET status=?, run_at=?, attempts=attempts+1, detail='', updated_at=?
		WHERE id=? AND status=? AND run_at=? AND (status <> 'review' OR
		NOT EXISTS (SELECT 1 FROM conversations WHERE id = timers.conversation_id))`,
		status, next, stamp(now), t.ID, t.Status, t.RunAt)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return err == nil
	}
	text := fmt.Sprintf("[Reminder] %s: %s", t.Title, a.Text)
	if !delayedAt.IsZero() {
		text = fmt.Sprintf("[Reminder] This reminder was delayed because Falco could not process it at %s. Decide whether it still needs action before proceeding.\n%s: %s", stamp(delayedAt), t.Title, a.Text)
	}
	chat, err := s.opts.Trigger(ctx, tx, reminderTitle(t), text)
	if err != nil || tx.Commit() != nil {
		return false
	}
	if s.opts.Wake != nil {
		s.opts.Wake(chat)
	}
	return true
}

// tell reports a timer problem by opening a fresh Back Office chat, if
// triggers are wired.
func (s *Service) tell(ctx context.Context, t Timer, text string) {
	if s.opts.Trigger == nil {
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	chat, err := s.opts.Trigger(ctx, tx, problemTitle(t), "[Timer] "+text)
	if err != nil {
		return
	}
	if tx.Commit() != nil {
		return
	}
	if s.opts.Wake != nil {
		s.opts.Wake(chat)
	}
}

// reminderTitle builds the title of the chat a reminder fire opens.
func reminderTitle(t Timer) string { return "Reminder: " + t.Title }

// reviewTitle builds the title of the chat a late timer's offer opens.
func reviewTitle(t Timer) string { return "Timer review: " + t.Title }

// problemTitle builds the title of the chat a timer problem report opens.
func problemTitle(t Timer) string { return "Timer problem: " + t.Title }

// outcomeTitle builds the title of the chat an occurrence outcome opens; the
// timer may be gone, in which case the title stays generic.
func outcomeTitle(timerTitle string) string {
	if timerTitle == "" {
		return "Timer outcome"
	}
	return "Timer outcome: " + timerTitle
}

// nextOccurrence skips every elapsed repeat without running it late.
func nextOccurrence(t Timer, now time.Time) time.Time {
	every := time.Duration(t.EverySeconds) * time.Second
	next, _ := time.Parse(time.RFC3339, t.RunAt)
	for !next.After(now) {
		next = next.Add(every)
	}
	return next
}

// lastOccurrence returns the most recent occurrence of a repeating timer at or
// before now: the one a late repeat offers to the agent, all earlier elapsed
// occurrences being discarded.
func lastOccurrence(t Timer, now time.Time) time.Time {
	every := time.Duration(t.EverySeconds) * time.Second
	next, _ := time.Parse(time.RFC3339, t.RunAt)
	last := next
	for !next.After(now) {
		last = next
		next = next.Add(every)
	}
	return last
}

// finish records an outcome. A repeating timer that did not end uncertain goes
// back to pending at its next future occurrence; missed occurrences are
// skipped, never run late.
func (s *Service) finish(ctx context.Context, t Timer, status, detail string, outcome Outcome) {
	if len(detail) > 500 {
		detail = strings.ToValidUTF8(detail[:500], "")
	}
	now := s.opts.Now()
	if !s.tracksOutcome(t) {
		if t.EverySeconds > 0 && status != StatusUncertain {
			next := nextOccurrence(t, now)
			_, _ = s.db.ExecContext(ctx, `UPDATE timers SET status = 'pending', run_at = ?, detail = ?, updated_at = ? WHERE id = ?`, stamp(next), detail, stamp(now), t.ID)
			return
		}
		_, _ = s.db.ExecContext(ctx, `UPDATE timers SET status = ?, detail = ?, updated_at = ? WHERE id = ?`, status, detail, stamp(now), t.ID)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	nextRun := t.RunAt
	if t.EverySeconds > 0 && status != StatusUncertain {
		status, nextRun = StatusPending, stamp(nextOccurrence(t, now))
	}
	res, err := tx.ExecContext(ctx, `UPDATE timers SET status=?, run_at=?, detail=?, updated_at=?
		WHERE id=? AND status='running' AND run_at=?`, status, nextRun, detail, stamp(now), t.ID, t.RunAt)
	if err != nil {
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return
	}
	if err := queueOutcomeTx(ctx, tx, t, outcome); err != nil {
		return
	}
	if tx.Commit() == nil {
		_ = s.deliverOutcomes(ctx)
	}
}
