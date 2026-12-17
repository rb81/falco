// Package autopilot lets one chat run for as long as it needs. A chat run is
// bounded (model calls, tool calls, time). With autopilot on, a run that only
// used up its budget is started again at once, so the agent carries on until
// it gives a final answer, the user stops it, or an optional token or time
// budget set by the user is used up. Autopilot never approves anything: held
// mail, contact changes, tool approvals and sender review still wait for the
// user.
package autopilot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
)

const (
	// Instruction is the fixed text the chat agent receives while autopilot is on.
	Instruction = "Autopilot is on: the user is away and wants the whole job done without being asked to continue. " +
		"Keep working until it is finished, then give your final answer. Do not stop to ask whether to carry on. " +
		"If a background task stopped at a limit and had made real progress, resume it. " +
		"Autopilot approves nothing: when something needs the user's decision, say so plainly and stop."

	// ContinueText is the message that starts the next run after one used up its budget.
	ContinueText = "Autopilot: the last run used up its limits. Carry on with the task above from where you stopped."

	// MaxHours bounds the optional time budget.
	MaxHours = 24 * 30
)

// Why a run was ended by autopilot, shown to the user.
const (
	ReasonStopped    = "You stopped it."
	ReasonTokens     = "The token budget was used up."
	ReasonTime       = "The time budget was used up."
	ReasonError      = "A run failed, so autopilot paused. Read the error in the chat."
	ReasonRepeating  = "The agent kept repeating the same step, so autopilot paused."
	ReasonOutOfRoom  = "The conversation could not continue, so autopilot paused."
	ReasonDisabledBy = "You turned it off."
)

// ErrInvalid reports a budget outside the allowed range.
var ErrInvalid = errors.New("invalid autopilot setting")

// Settings is the autopilot state of one conversation.
type Settings struct {
	Enabled bool `json:"enabled"`
	// MaxTokens is the optional budget of input plus output tokens used by the
	// agent and its workers since autopilot was turned on. Zero means none.
	MaxTokens int64 `json:"max_tokens"`
	// MaxSeconds is the optional time budget since autopilot was turned on. Zero means none.
	MaxSeconds int64 `json:"max_seconds"`
	// Runs counts the automatic restarts since autopilot was turned on.
	Runs int64 `json:"runs"`
	// Reason says why autopilot turned itself off, when it did.
	Reason     string    `json:"reason"`
	StartedAt  time.Time `json:"started_at"`
	BaseTokens int64     `json:"-"`
}

// Store keeps the autopilot state of conversations.
type Store struct{ db *sql.DB }

// New creates the table if needed.
func New(ctx context.Context, db *sql.DB) (*Store, error) {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS conversation_autopilot (
		conversation_id TEXT PRIMARY KEY,
		enabled INTEGER NOT NULL CHECK(enabled IN (0, 1)),
		max_tokens INTEGER NOT NULL CHECK(max_tokens >= 0),
		max_seconds INTEGER NOT NULL CHECK(max_seconds >= 0),
		runs INTEGER NOT NULL DEFAULT 0,
		reason TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL,
		base_tokens INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		return nil, fmt.Errorf("create autopilot table: %w", err)
	}
	return &Store{db: db}, nil
}

// Get returns the state of a conversation; a conversation never set up is off.
func (s *Store) Get(ctx context.Context, id string) (Settings, error) {
	var out Settings
	var started string
	err := s.db.QueryRowContext(ctx, `SELECT enabled, max_tokens, max_seconds, runs, reason, started_at, base_tokens
		FROM conversation_autopilot WHERE conversation_id = ?`, id).
		Scan(&out.Enabled, &out.MaxTokens, &out.MaxSeconds, &out.Runs, &out.Reason, &started, &out.BaseTokens)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("read autopilot: %w", err)
	}
	out.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
	return out, nil
}

// Enable turns autopilot on with optional budgets (zero means none). baseTokens
// is what the conversation has used so far, so the budget counts from now.
func (s *Store) Enable(ctx context.Context, id string, maxTokens, maxSeconds, baseTokens int64) error {
	if maxTokens < 0 || maxSeconds < 0 || maxSeconds > MaxHours*3600 || baseTokens < 0 {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO conversation_autopilot
		(conversation_id, enabled, max_tokens, max_seconds, runs, reason, started_at, base_tokens)
		VALUES (?, 1, ?, ?, 0, '', ?, ?)
		ON CONFLICT(conversation_id) DO UPDATE SET enabled = 1, max_tokens = excluded.max_tokens,
		max_seconds = excluded.max_seconds, runs = 0, reason = '', started_at = excluded.started_at,
		base_tokens = excluded.base_tokens`,
		id, maxTokens, maxSeconds, time.Now().UTC().Format(time.RFC3339Nano), baseTokens)
	if err != nil {
		return fmt.Errorf("enable autopilot: %w", err)
	}
	return nil
}

// Disable turns autopilot off and keeps the reason. A conversation that never
// had autopilot is left alone.
func (s *Store) Disable(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversation_autopilot SET enabled = 0, reason = ?
		WHERE conversation_id = ? AND enabled = 1`, reason, id)
	if err != nil {
		return fmt.Errorf("disable autopilot: %w", err)
	}
	return nil
}

// addRun counts one automatic restart.
func (s *Store) addRun(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversation_autopilot SET runs = runs + 1 WHERE conversation_id = ?`, id)
	return err
}

// Delete forgets a conversation's state (when the conversation is deleted).
func (s *Store) Delete(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM conversation_autopilot WHERE conversation_id = ?`, id)
	return err
}

// Runner is what the controller wraps: the loop the waker runs.
type Runner interface {
	Run(ctx context.Context, id string) (string, error)
	HasPending(ctx context.Context, id string) (bool, error)
	PendingConversations(ctx context.Context) ([]string, error)
}

// Controller restarts runs for conversations with autopilot on. It wraps the
// loop given to the waker, so no other code needs to know about it.
type Controller struct {
	Store *Store
	Inner Runner
	// Tokens returns the tokens the conversation and its workers have used.
	Tokens func(ctx context.Context, id string) (int64, error)
	// Wake asks the waker for another run of the conversation.
	Wake func(id string)
	Now  func() time.Time
}

// Run runs the conversation once. If autopilot is on and the run only used up
// its limits, it queues the continue message and wakes the conversation.
func (c *Controller) Run(ctx context.Context, id string) (string, error) {
	answer, err := c.Inner.Run(ctx, id)
	if ctx.Err() != nil {
		return answer, err
	}
	c.afterRun(id, err)
	return answer, err
}

// HasPending passes through to the wrapped loop.
func (c *Controller) HasPending(ctx context.Context, id string) (bool, error) {
	return c.Inner.HasPending(ctx, id)
}

// PendingConversations passes through to the wrapped loop.
func (c *Controller) PendingConversations(ctx context.Context) ([]string, error) {
	return c.Inner.PendingConversations(ctx)
}

// afterRun decides what autopilot does once a run ended with runErr. It uses
// its own context so a restart is not lost when the run's context has ended.
func (c *Controller) afterRun(id string, runErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := c.Store.Get(ctx, id)
	if err != nil || !st.Enabled || runErr == nil {
		// A final answer ends the job; autopilot stays on for the next one.
		return
	}
	if !errors.Is(runErr, orchestrator.ErrRunSpent) {
		reason := ReasonError
		switch {
		case errors.Is(runErr, orchestrator.ErrLoopLimit):
			reason = ReasonOutOfRoom
			if errors.Is(runErr, orchestrator.ErrRepeated) {
				reason = ReasonRepeating
			}
		}
		_ = c.Store.Disable(ctx, id, reason)
		return
	}
	if reason := c.exhausted(ctx, id, st); reason != "" {
		_ = c.Store.Disable(ctx, id, reason)
		return
	}
	if _, err := inbox.Send(ctx, c.Store.db, inbox.Conversation(id), ContinueText); err != nil {
		_ = c.Store.Disable(ctx, id, ReasonError)
		return
	}
	_ = c.Store.addRun(ctx, id)
	c.Wake(id)
}

// exhausted returns the reason a budget is used up, or "" if there is room.
func (c *Controller) exhausted(ctx context.Context, id string, st Settings) string {
	if st.MaxSeconds > 0 {
		now := time.Now
		if c.Now != nil {
			now = c.Now
		}
		if now().Sub(st.StartedAt) >= time.Duration(st.MaxSeconds)*time.Second {
			return ReasonTime
		}
	}
	if st.MaxTokens > 0 {
		used, err := c.Tokens(ctx, id)
		if err != nil || used-st.BaseTokens >= st.MaxTokens {
			// If usage cannot be read, a token budget cannot be honoured, so stop.
			return ReasonTokens
		}
	}
	return ""
}
