// Tests for autopilot: restarts after a spent run, and every reason it stops.
package autopilot

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
	"falco/internal/storage"
)

// fakeRunner returns a fixed error from Run.
type fakeRunner struct{ err error }

func (f fakeRunner) Run(context.Context, string) (string, error)            { return "", f.err }
func (f fakeRunner) HasPending(context.Context, string) (bool, error)       { return false, nil }
func (f fakeRunner) PendingConversations(context.Context) ([]string, error) { return nil, nil }

// spent builds the error a run gives when it used its budget.
func spent() error { return fmt.Errorf("run: %w", orchestrator.ErrRunSpent) }

func setup(t *testing.T, runErr error) (*Controller, string, *[]string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := New(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var woken []string
	return &Controller{Store: store, Inner: fakeRunner{runErr},
		Tokens: func(context.Context, string) (int64, error) { return 1000, nil },
		Wake:   func(id string) { woken = append(woken, id) }}, id, &woken
}

func pendingCount(t *testing.T, c *Controller, id string) int {
	t.Helper()
	msgs, err := inbox.Pending(context.Background(), c.Store.db, inbox.Conversation(id), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

// A spent run is restarted; off means nothing happens.
func TestRestartsSpentRunOnlyWhenOn(t *testing.T) {
	ctx := context.Background()
	c, id, woken := setup(t, spent())
	_, _ = c.Run(ctx, id)
	if len(*woken) != 0 || pendingCount(t, c, id) != 0 {
		t.Fatal("autopilot off must not restart anything")
	}
	if err := c.Store.Enable(ctx, id, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, _ = c.Run(ctx, id)
	st, _ := c.Store.Get(ctx, id)
	if len(*woken) != 1 || pendingCount(t, c, id) != 1 || !st.Enabled || st.Runs != 1 {
		t.Fatalf("expected one restart: woken %v, state %+v", *woken, st)
	}
}

// A final answer, a failure and a repeated step never restart; failures and
// repeats turn autopilot off with a reason.
func TestStopsOnAnswerFailureAndRepeat(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		err    error
		on     bool
		reason string
	}{
		{nil, true, ""},
		{errors.New("provider down"), false, ReasonError},
		{fmt.Errorf("x: %w", orchestrator.ErrLoopLimit), false, ReasonOutOfRoom},
	}
	for _, tc := range cases {
		c, id, woken := setup(t, tc.err)
		_ = c.Store.Enable(ctx, id, 0, 0, 0)
		_, _ = c.Run(ctx, id)
		st, _ := c.Store.Get(ctx, id)
		if len(*woken) != 0 || st.Enabled != tc.on || st.Reason != tc.reason {
			t.Fatalf("%v: woken %v, state %+v", tc.err, *woken, st)
		}
	}
}

// Optional budgets end autopilot; with none set it carries on.
func TestBudgets(t *testing.T) {
	ctx := context.Background()
	c, id, woken := setup(t, spent())
	_ = c.Store.Enable(ctx, id, 500, 0, 400) // used 1000-400 = 600 >= 500
	_, _ = c.Run(ctx, id)
	if st, _ := c.Store.Get(ctx, id); st.Enabled || st.Reason != ReasonTokens || len(*woken) != 0 {
		t.Fatalf("token budget: %+v", st)
	}
	_ = c.Store.Enable(ctx, id, 5000, 0, 400)
	_, _ = c.Run(ctx, id)
	if st, _ := c.Store.Get(ctx, id); !st.Enabled || len(*woken) != 1 {
		t.Fatalf("room left in the token budget: %+v", st)
	}
	_ = c.Store.Enable(ctx, id, 0, 60, 0)
	c.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	_, _ = c.Run(ctx, id)
	if st, _ := c.Store.Get(ctx, id); st.Enabled || st.Reason != ReasonTime {
		t.Fatalf("time budget: %+v", st)
	}
	if err := c.Store.Enable(ctx, id, -1, 0, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative budget: %v", err)
	}
}

// Disabling a conversation that never had autopilot changes nothing.
func TestDisableUnknownIsHarmless(t *testing.T) {
	c, id, _ := setup(t, nil)
	if err := c.Store.Disable(context.Background(), id, ReasonStopped); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.Store.Get(context.Background(), id); st.Reason != "" {
		t.Fatalf("%+v", st)
	}
}
