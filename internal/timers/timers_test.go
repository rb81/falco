// These tests check the timer service with a controllable clock and a fake
// performer: reminders, scheduled operations, repeats, missed and uncertain
// outcomes, claiming, limits and cancelling.
package timers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

const testPlugin = `/*
---
id: testmail
name: Test mail
version: 1.0.0
adapter: channel
purpose: Test channel.
identifiers: [email]
permissions:
  helpers: [log]
---
*/
throw new Error('not executed');`

type fakePerf struct {
	mu    sync.Mutex
	calls []string
	err   error
}

// trackingPerf reports a typed adapter outcome without returning provider text.
type trackingPerf struct {
	*fakePerf
	outcome Outcome
	err     error
	after   func()
}

// Perform records the send and optionally runs a callback before it returns.
func (p *trackingPerf) Perform(ctx context.Context, instance, op string, args []byte, key string) (string, error) {
	result, err := p.fakePerf.Perform(ctx, instance, op, args, key)
	if p.after != nil {
		p.after()
	}
	return result, err
}

// TracksTimerOutcome marks only sends as having adapter-owned outcomes.
func (p *trackingPerf) TracksTimerOutcome(op string) bool { return op == "send" }

// TimerOutcome returns the adapter's controlled result for a claimed occurrence.
func (p *trackingPerf) TimerOutcome(context.Context, string, Occurrence) (Outcome, error) {
	return p.outcome, p.err
}

func (f *fakePerf) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakePerf) Perform(_ context.Context, inst, op string, args []byte, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, inst+"/"+op+"/"+key)
	return "ok", f.err
}
func (f *fakePerf) Schedulable(_ context.Context, _, op string) bool { return op == "send" }

// advancingPreparer simulates a clock advancing while deferred data is prepared.
type advancingPreparer struct {
	*fakePerf
	advance func()
}

// Prepare returns unchanged arguments after advancing the service clock.
func (p *advancingPreparer) Prepare(_ context.Context, _, _ string, args []byte) (Prepared, error) {
	p.advance()
	return Prepared{Args: args, Save: func(context.Context, *sql.Tx, int64) error {
		return errors.New("snapshot writer must not run after the timer becomes due")
	}}, nil
}

type fixture struct {
	svc   *Service
	perf  *fakePerf
	now   time.Time
	notes []string // every chat the trigger opened, as "title: text"
	chats []string // the ids of the chats the trigger opened
	// triggerErr makes the trigger fail while set, as a missing Back Office
	// workspace would in the running app.
	triggerErr error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	p, err := store.InstallBuiltIn(ctx, testPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "mail", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Mail", Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{perf: &fakePerf{}, now: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	f.svc = New(db, f.perf, Options{
		Now:         func() time.Time { return f.now },
		Trigger:     f.openChat,
		IsUncertain: func(err error) bool { return strings.Contains(err.Error(), "uncertain") },
	})
	return f
}

// openChat is the fixture's trigger: it opens a chat inside tx like the
// running app does — the chat, its title and its event message — unless
// triggerErr is set.
func (f *fixture) openChat(ctx context.Context, tx *sql.Tx, title, text string) (string, error) {
	if f.triggerErr != nil {
		return "", f.triggerErr
	}
	id, err := inbox.CreateConversationTx(ctx, tx)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET title = ? WHERE id = ?`, title, id); err != nil {
		return "", err
	}
	if _, err := inbox.SendEventTx(ctx, tx, id, text); err != nil {
		return "", err
	}
	f.chats = append(f.chats, id)
	f.notes = append(f.notes, title+": "+text)
	return id, nil
}

// chatText returns the single event message of one opened chat.
func (f *fixture) chatText(t *testing.T, id string) string {
	t.Helper()
	messages, err := inbox.History(context.Background(), f.svc.db, inbox.Conversation(id), 0, 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("chat history: %+v %v", messages, err)
	}
	return messages[0].Content
}

// lastChatText returns the event message of the most recently opened chat.
func (f *fixture) lastChatText(t *testing.T) string {
	t.Helper()
	if len(f.chats) == 0 {
		t.Fatal("no chat was opened")
	}
	return f.chatText(t, f.chats[len(f.chats)-1])
}

func (f *fixture) sendTimer(t *testing.T, at time.Duration, every int) Timer {
	t.Helper()
	tm, err := f.svc.Create(context.Background(), CreateInput{ConversationID: "c1", InstanceID: "mail", Operation: "send",
		Args: json.RawMessage(`{"body":"x"}`), Title: "Send it", RunAt: f.now.Add(at), EverySeconds: every, CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// TestReminderFires checks a reminder is delivered once, on time, in a fresh
// chat that carries its text.
func TestReminderFires(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm, err := f.svc.Create(ctx, CreateInput{ConversationID: "c1", Text: "stand up", Title: "Standup", RunAt: f.now.Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	f.svc.fireDue(ctx)
	if len(f.chats) != 0 {
		t.Fatal("fired early")
	}
	f.now = f.now.Add(time.Hour)
	f.svc.fireDue(ctx)
	f.svc.fireDue(ctx)
	if len(f.chats) != 1 || !strings.Contains(f.lastChatText(t), "stand up") {
		t.Fatalf("chats: %v", f.notes)
	}
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusDone {
		t.Fatalf("status %s", got.Status)
	}
}

// TestOperationRunsWithStableKey checks scheduled operations reach the performer.
func TestOperationRunsWithStableKey(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm := f.sendTimer(t, time.Minute, 0)
	f.now = f.now.Add(time.Minute)
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 1 || !strings.HasPrefix(f.perf.calls[0], "mail/send/timer-1-") {
		t.Fatalf("calls: %v", f.perf.calls)
	}
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusDone {
		t.Fatalf("status %s", got.Status)
	}
}

// TestReplaceHasOneWinner keeps the original or exactly one replacement pending.
func TestReplaceHasOneWinner(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	old := f.sendTimer(t, time.Hour, 0)
	in := CreateInput{ConversationID: "c1", InstanceID: "mail", Operation: "send", Args: json.RawMessage(`{"body":"new"}`),
		Title: "Replacement", RunAt: f.now.Add(2 * time.Hour), CreatedBy: "user"}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.svc.Replace(ctx, old.ID, in)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("replacement winners: %d", wins)
	}
	pending, err := f.svc.List(ctx, true, 200)
	if err != nil || len(pending) != 1 || pending[0].ID == old.ID {
		t.Fatalf("pending replacements: %#v %v", pending, err)
	}
	if original, err := f.svc.Get(ctx, old.ID); err != nil || original.Status != StatusCancelled {
		t.Fatalf("original: %#v %v", original, err)
	}
}

// TestStaleMissedClaimCannotOverrideCancellation checks the late-fire race.
func TestStaleMissedClaimCannotOverrideCancellation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	old := f.sendTimer(t, time.Minute, 0)
	if err := f.svc.Cancel(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	f.svc.fire(ctx, old)
	got, err := f.svc.Get(ctx, old.ID)
	if err != nil || got.Status != StatusCancelled {
		t.Fatalf("stale claim changed cancelled timer: %#v %v", got, err)
	}
}

// TestReplaceFireCancelRaceAllowsOneWinner covers competing state transitions.
func TestReplaceFireCancelRaceAllowsOneWinner(t *testing.T) {
	for range 3 {
		f := newFixture(t)
		ctx := context.Background()
		old := f.sendTimer(t, time.Hour, 0)
		in := CreateInput{InstanceID: "mail", Operation: "send", Args: json.RawMessage(`{"body":"new"}`),
			Title: "New", RunAt: f.now.Add(2 * time.Hour), CreatedBy: "user"}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, action := range []func(){
			func() { _, _ = f.svc.Replace(ctx, old.ID, in) },
			func() { _ = f.svc.Cancel(ctx, old.ID) },
			func() { f.svc.fire(ctx, old) },
		} {
			wg.Add(1)
			go func(action func()) { defer wg.Done(); <-start; action() }(action)
		}
		close(start)
		wg.Wait()
		pending, err := f.svc.List(ctx, true, 200)
		if err != nil || len(pending) > 1 || (len(pending) == 1 && f.perf.count() != 0) || f.perf.count() > 1 {
			t.Fatalf("race pending=%+v calls=%d err=%v", pending, f.perf.count(), err)
		}
		original, err := f.svc.Get(ctx, old.ID)
		if err != nil || (original.Status != StatusCancelled && original.Status != StatusDone) {
			t.Fatalf("race original=%+v err=%v", original, err)
		}
	}
}

// TestReplaceAtPendingLimit swaps one slot rather than exceeding the limit.
func TestReplaceAtPendingLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var old Timer
	for range MaxPending {
		old = f.sendTimer(t, time.Hour, 0)
	}
	in := CreateInput{InstanceID: "mail", Operation: "send", Args: json.RawMessage(`{"body":"replacement"}`),
		Title: "Replacement", RunAt: f.now.Add(2 * time.Hour), CreatedBy: "user"}
	if _, err := f.svc.Replace(ctx, old.ID, in); err != nil {
		t.Fatal(err)
	}
	pending, err := f.svc.List(ctx, true, 200)
	if err != nil || len(pending) != MaxPending {
		t.Fatalf("pending after replacement: %d %v", len(pending), err)
	}
	if _, err := f.svc.Create(ctx, in); !errors.Is(err, ErrTooMany) {
		t.Fatalf("pending limit after replacement: %v", err)
	}
}

// TestLateOfferWithoutConversation checks a late timer is offered for review
// in a fresh chat even when its originating conversation is gone: within the
// window the offer no longer depends on that chat existing.
func TestLateOfferWithoutConversation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rep := f.sendTimer(t, time.Minute, 3600) // conversation "c1" does not exist
	one := f.sendTimer(t, time.Minute, 0)
	f.now = f.now.Add(5 * time.Hour) // Falco was off
	if !f.svc.fireDue(ctx) {
		t.Fatal("sweep failed")
	}
	if len(f.perf.calls) != 0 {
		t.Fatalf("late timers ran: %v", f.perf.calls)
	}
	if len(f.chats) != 2 {
		t.Fatalf("offer chats: %v", f.notes)
	}
	for _, id := range []int64{one.ID, rep.ID} {
		got, _ := f.svc.Get(ctx, id)
		if got.Status != StatusReview {
			t.Fatalf("timer %d not offered: %+v", id, got)
		}
		// The timer is linked to its offer chat, which stays connected while
		// the timer lives.
		if got.ConversationID == "" || got.ConversationID == "c1" {
			t.Fatalf("timer %d not linked to its offer chat: %+v", id, got)
		}
	}
	if text := f.chatText(t, f.chats[0]); !strings.Contains(text, "timer_run") || !strings.Contains(text, "timer_discard") {
		t.Fatalf("offer text: %q", text)
	}
}

// TestHardDelete checks the owner hard delete: guards and row removal with
// its outcome history.
func TestHardDelete(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm := f.sendTimer(t, time.Hour, 0)
	if err := f.svc.Delete(ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, tm.ID); err != ErrNotFound {
		t.Fatalf("get after delete = %v", err)
	}
	if err := f.svc.Delete(ctx, tm.ID); err != ErrNotFound {
		t.Fatalf("second delete = %v", err)
	}
	// A running timer cannot be deleted.
	run := f.sendTimer(t, 0, 0)
	f.now = f.now.Add(time.Minute)
	f.svc.fireDue(ctx) // claims and runs it to done; force it back to running
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET status='running' WHERE id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, run.ID); err == nil {
		t.Fatal("deleted a running timer")
	}
	// Outcome history goes with the timer.
	f.svc.perf = &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: OutcomeSent, MessageID: 1}}
	tracked := f.sendTimer(t, 0, 0)
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tracked.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Minute)
	f.svc.fireDue(ctx)
	var outcomes int
	if err := f.svc.db.QueryRow(`SELECT count(*) FROM timer_outcomes WHERE timer_id=?`, tracked.ID).Scan(&outcomes); err != nil || outcomes != 1 {
		t.Fatalf("outcomes = %d, %v", outcomes, err)
	}
	if err := f.svc.Delete(ctx, tracked.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.db.QueryRow(`SELECT count(*) FROM timer_outcomes WHERE timer_id=?`, tracked.ID).Scan(&outcomes); err != nil || outcomes != 0 {
		t.Fatalf("outcomes after delete = %d, %v", outcomes, err)
	}
}

// TestLateReminderDelivery checks that a missed reminder comes back once,
// with its own text and delay context, even when dispatch needs a retry.
func TestLateReminderDelivery(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := f.svc.Create(ctx, CreateInput{ConversationID: conv, Text: "stand up", Title: "Standup", RunAt: f.now.Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(3 * time.Hour)
	var wakes []string
	f.svc.opts.Wake = func(chat string) { wakes = append(wakes, chat) }
	if _, err := f.svc.db.ExecContext(ctx, `CREATE TRIGGER reject_reminder BEFORE INSERT ON inbox_messages BEGIN SELECT RAISE(FAIL,'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if f.svc.fireDue(ctx) {
		t.Fatal("sweep did not report the failed delivery")
	}
	if got, err := f.svc.Get(ctx, tm.ID); err != nil || got.Status != StatusPending || got.Attempts != 0 || len(f.chats) != 0 || len(wakes) != 0 {
		t.Fatalf("failed delivery did not roll back: %+v, %v, chats %v", got, err, f.chats)
	}
	var chats int
	if err := f.svc.db.QueryRowContext(ctx, `SELECT count(*) FROM conversations`).Scan(&chats); err != nil || chats != 1 {
		t.Fatalf("failed delivery left a conversation behind: %d, %v", chats, err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `DROP TRIGGER reject_reminder`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		restarted := New(f.svc.db, f.perf, f.svc.opts)
		if err := restarted.Recover(ctx); err != nil || !restarted.fireDue(ctx) {
			t.Fatalf("restart sweep failed: %v", err)
		}
	}
	if got, err := f.svc.Get(ctx, tm.ID); err != nil || got.Status != StatusDone || got.Attempts != 1 || len(f.chats) != 1 || f.chats[0] == conv {
		t.Fatalf("delivered timer = %+v, %v; opened %v", got, err, f.chats)
	}
	if len(wakes) != 1 || wakes[0] != f.chats[0] {
		t.Fatalf("wakes = %v; opened %v", wakes, f.chats)
	}
	if text := f.lastChatText(t); !strings.Contains(text, "was delayed") || !strings.Contains(text, tm.RunAt) ||
		!strings.Contains(text, "Decide whether it still needs action") || !strings.Contains(text, "Standup: stand up") ||
		strings.Contains(text, "timer_run") || strings.Contains(text, "timer_discard") {
		t.Fatalf("single delayed reminder event: %q", text)
	}
}

// TestRecoverLegacyReminderOffers preserves a surviving offer and delivers the
// reminder text directly if the old offer chat no longer exists.
func TestRecoverLegacyReminderOffers(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	chat, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	var attached, detached int64
	for _, offer := range []struct {
		chat, text string
		id         *int64
	}{{chat, "check the calendar", &attached}, {"removed-chat", "water the plants", &detached}} {
		tm, err := f.svc.Create(ctx, CreateInput{ConversationID: offer.chat, Text: offer.text, Title: "Reminder",
			RunAt: f.now, CreatedBy: "agent"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET status = 'review' WHERE id = ?`, tm.ID); err != nil {
			t.Fatal(err)
		}
		*offer.id = tm.ID
	}
	f.now = f.now.Add(time.Hour)
	for range 2 {
		if err := f.svc.Recover(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := f.svc.Get(ctx, attached); err != nil || got.Status != StatusReview || got.ConversationID != chat {
		t.Fatalf("attached offer changed: %+v, %v", got, err)
	}
	if got, err := f.svc.Get(ctx, detached); err != nil || got.Status != StatusDone || len(f.chats) != 1 {
		t.Fatalf("detached offer not delivered once: %+v, %v, chats %v", got, err, f.chats)
	}
	if text := f.lastChatText(t); !strings.Contains(text, "was delayed") || !strings.Contains(text, "water the plants") || strings.Contains(text, "timer_run") {
		t.Fatalf("recovered event: %q", text)
	}
}

// TestLateTimerRepeatingReminder checks that only the latest missed occurrence
// is delivered and the next future occurrence stays scheduled.
func TestLateTimerRepeatingReminder(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	start := f.now
	tm, err := f.svc.Create(ctx, CreateInput{ConversationID: "original", Text: "stretch", Title: "Stretch",
		RunAt: start.Add(time.Hour), EverySeconds: 3600, CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(5*time.Hour + 20*time.Minute)
	if !f.svc.fireDue(ctx) || !f.svc.fireDue(ctx) {
		t.Fatal("sweep failed")
	}
	got, err := f.svc.Get(ctx, tm.ID)
	if err != nil || len(f.chats) != 1 || got.Status != StatusPending ||
		got.RunAt != stamp(start.Add(6*time.Hour)) || got.Attempts != 1 {
		t.Fatalf("repeat = %+v, %v; opened %d chats", got, err, len(f.chats))
	}
	if text := f.lastChatText(t); !strings.Contains(text, stamp(start.Add(5*time.Hour))) || !strings.Contains(text, "stretch") {
		t.Fatalf("latest reminder event: %q", text)
	}
}

// TestLateTimerDiscard checks the agent can drop a late one-shot instead of
// running it; it is recorded as missed and never performed.
func TestLateTimerDiscard(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	tm := f.sendTimer(t, 0, 0)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(DefaultGrace + time.Second)
	f.svc.fireDue(ctx)
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusReview {
		t.Fatalf("not offered: %+v", got)
	}
	if err := f.svc.DiscardReview(ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusMissed || got.Detail != string(FailureMissed) {
		t.Fatalf("discarded one-shot: %+v", got)
	}
	if f.perf.count() != 0 {
		t.Fatal("discarded timer ran")
	}
}

// TestLateRepeatReview checks a late repeat offers only its most recent
// elapsed occurrence, the agent's decision applies to the most recent elapsed
// occurrence at decision time, and the repeat continues either way.
func TestLateRepeatReview(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	start := f.now
	rep := f.sendTimer(t, time.Hour, 24*3600) // daily, first occurrence start+1h
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, rep.ID); err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(3 * 24 * time.Hour) // Falco was off for three days
	f.svc.fireDue(ctx)
	got, _ := f.svc.Get(ctx, rep.ID)
	if got.Status != StatusReview {
		t.Fatalf("repeat was not offered: %+v", got)
	}
	// The offered occurrence is the last elapsed one (start+49h); the earlier
	// two (start+1h, start+25h) are discarded with it.
	if got.RunAt != stamp(start.Add(49*time.Hour)) {
		t.Fatalf("offered occurrence %s", got.RunAt)
	}
	// The agent waits a day; a fourth occurrence elapses while it decides.
	f.now = start.Add(4 * 24 * time.Hour)
	if _, err := f.svc.RunReview(ctx, rep.ID); err != nil {
		t.Fatal(err)
	}
	// The run applies to the most recent elapsed occurrence at decision time
	// (start+73h), with the stable idempotency key, and the repeat continues at
	// its next future occurrence (start+97h).
	wantKey := fmt.Sprintf("mail/send/timer-%d-%s", rep.ID, stamp(start.Add(73*time.Hour)))
	if f.perf.count() != 1 || f.perf.calls[0] != wantKey {
		t.Fatalf("ran %v, want %s", f.perf.calls, wantKey)
	}
	got, _ = f.svc.Get(ctx, rep.ID)
	if got.Status != StatusPending || got.RunAt != stamp(start.Add(97*time.Hour)) {
		t.Fatalf("repeat did not continue: %+v", got)
	}
	// Discarding a offered repeat also continues at the next future occurrence.
	rep2 := f.sendTimer(t, time.Hour, 24*3600)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, rep2.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(2 * 24 * time.Hour)
	f.svc.fireDue(ctx)
	if got, _ := f.svc.Get(ctx, rep2.ID); got.Status != StatusReview {
		t.Fatalf("second repeat not offered: %+v", got)
	}
	if err := f.svc.DiscardReview(ctx, rep2.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = f.svc.Get(ctx, rep2.ID)
	next, _ := time.Parse(time.RFC3339, got.RunAt)
	if got.Status != StatusPending || !next.After(f.now) || got.Detail != string(FailureMissed) {
		t.Fatalf("discarded repeat: %+v", got)
	}
	if f.perf.count() != 1 {
		t.Fatalf("discarded repeat ran: %v", f.perf.calls)
	}
}

// TestLateTrackedReview checks a reviewed scheduled send records its outcome
// when the agent runs it or discards it.
func TestLateTrackedReview(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.perf = &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: OutcomeSent, MessageID: 42}}
	run := f.sendTimer(t, 0, 0)
	drop := f.sendTimer(t, 0, 0)
	for _, id := range []int64{run.ID, drop.ID} {
		if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, id); err != nil {
			t.Fatal(err)
		}
	}
	f.now = f.now.Add(DefaultGrace + time.Second)
	f.svc.fireDue(ctx)
	for _, id := range []int64{run.ID, drop.ID} {
		if got, _ := f.svc.Get(ctx, id); got.Status != StatusReview {
			t.Fatalf("timer %d not offered: %+v", id, got)
		}
	}
	// The agent runs the first: the send goes out late and records its outcome.
	if _, err := f.svc.RunReview(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, run.ID); got.Status != StatusDone {
		t.Fatalf("run timer: %+v", got)
	}
	if f.perf.count() != 1 {
		t.Fatalf("ran %v", f.perf.calls)
	}
	// The agent discards the second: it is missed, with its outcome recorded.
	if err := f.svc.DiscardReview(ctx, drop.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, drop.ID); got.Status != StatusMissed {
		t.Fatalf("dropped timer: %+v", got)
	}
	for _, tc := range []struct {
		id      int64
		outcome string
	}{{run.ID, "sent"}, {drop.ID, "missed"}} {
		var state string
		var delivered int
		if err := f.svc.db.QueryRowContext(ctx, `SELECT outcome,delivered FROM timer_outcomes WHERE timer_id=?`, tc.id).Scan(&state, &delivered); err != nil ||
			state != tc.outcome || delivered != 1 {
			t.Fatalf("timer %d handoff: %s %d %v", tc.id, state, delivered, err)
		}
	}
	// Every offer and every outcome opened its own fresh chat; the
	// originating conversation received nothing.
	if len(f.chats) != 4 {
		t.Fatalf("chats: %v", f.notes)
	}
	messages, err := inbox.History(ctx, f.svc.db, inbox.Conversation(conv), 0, 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("originating chat received notes: %+v %v", messages, err)
	}
}

// TestLateBeyondWindow checks timers too late to bring back are discarded as
// before, with no offer chat: a one-shot is missed, a repeat skips to its next
// occurrence and runs there.
func TestLateBeyondWindow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	one := f.sendTimer(t, 0, 0)
	reminder, err := f.svc.Create(ctx, CreateInput{ConversationID: conv, Text: "stand up",
		Title: "Standup", RunAt: f.now, CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	// A repeat whose most recent elapsed occurrence is also beyond the window:
	// its interval is longer than the window itself.
	rep := f.sendTimer(t, 0, int((MaxLate+time.Hour)/time.Second))
	for _, id := range []int64{one.ID, rep.ID} {
		if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, id); err != nil {
			t.Fatal(err)
		}
	}
	f.now = f.now.Add(MaxLate + time.Second)
	if !f.svc.fireDue(ctx) {
		t.Fatal("sweep failed")
	}
	for _, id := range []int64{one.ID, reminder.ID} {
		if got, err := f.svc.Get(ctx, id); err != nil || got.Status != StatusMissed {
			t.Fatalf("one-shot: %+v, %v", got, err)
		}
	}
	got, _ := f.svc.Get(ctx, rep.ID)
	next, _ := time.Parse(time.RFC3339, got.RunAt)
	if got.Status != StatusPending || !next.After(f.now) {
		t.Fatalf("repeat: %+v", got)
	}
	if f.perf.count() != 0 {
		t.Fatal("discarded timers ran")
	}
	if len(f.chats) != 0 {
		t.Fatalf("unexpected offer chats: %v", f.notes)
	}
	// The repeat runs at its next occurrence, on time.
	f.now = next
	f.svc.fireDue(ctx)
	if f.perf.count() != 1 {
		t.Fatalf("repeat did not run at its next occurrence: %v", f.perf.calls)
	}
}

// TestLateRepeatWindowUsesLastOccurrence checks the lateness window of a
// repeat is measured against the occurrence it offers, not the first elapsed
// one: a daily timer offline for 40 days still offers its latest occurrence,
// which is only a day late.
func TestLateRepeatWindowUsesLastOccurrence(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	start := f.now
	rep := f.sendTimer(t, time.Hour, 24*3600) // daily, first occurrence start+1h
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, rep.ID); err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(40 * 24 * time.Hour)
	if !f.svc.fireDue(ctx) {
		t.Fatal("sweep failed")
	}
	got, _ := f.svc.Get(ctx, rep.ID)
	if got.Status != StatusReview {
		t.Fatalf("repeat was discarded instead of offered: %+v", got)
	}
	// The offered occurrence is the most recent elapsed one: start+937h, which
	// is 23 hours late, while the first elapsed one is 40 days late.
	if got.RunAt != stamp(start.Add(937*time.Hour)) {
		t.Fatalf("offered occurrence %s", got.RunAt)
	}
}

// TestFailureAndUncertain checks errors are recorded, reported and not retried.
func TestFailureAndUncertain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	failing := f.sendTimer(t, 0, 0)
	f.perf.err = errors.New("credential-looking-data " + strings.Repeat("x", 10000))
	f.svc.fireDue(ctx)
	if got, _ := f.svc.Get(ctx, failing.ID); got.Status != StatusFailed || got.Detail != string(FailureUnknown) {
		t.Fatalf("failed: %+v", got)
	}
	if strings.Contains(strings.Join(f.notes, " "), "credential-looking-data") {
		t.Fatal("notification exposed an error")
	}
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET detail = ? WHERE id = ?`, "historical-secret", failing.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, failing.ID); got.Detail != string(FailureUnknown) {
		t.Fatalf("historical detail was not sanitized: %q", got.Detail)
	}
	unsure := f.sendTimer(t, 0, 3600)
	f.perf.err = errors.New("delivery is uncertain")
	f.svc.fireDue(ctx)
	got, _ := f.svc.Get(ctx, unsure.ID)
	if got.Status != StatusUncertain {
		t.Fatalf("uncertain repeat must stop: %+v", got)
	}
	n := len(f.perf.calls)
	f.now = f.now.Add(2 * time.Hour)
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != n || len(f.notes) != 2 {
		t.Fatalf("retried or unreported: %d calls, notes %v", len(f.perf.calls)-n, f.notes)
	}
}

// TestOutcomeHandoff covers terminal outcomes, repeated recovery and late sends.
func TestOutcomeHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, status string
		runErr                error
		lateBy                time.Duration
		recover               bool
	}{
		{"sent", "sent", StatusDone, nil, 0, false},
		{"held", "held", StatusDone, nil, 0, false},
		{"failed", "failed", StatusFailed, errors.New("secret failure"), 0, false},
		{"uncertain", "uncertain", StatusUncertain, errors.New("secret uncertain"), 0, false},
		{"missed", "missed", StatusMissed, nil, MaxLate + time.Second, false},
		{"recovered", "uncertain", StatusUncertain, nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			p := &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: OutcomeState(tc.outcome), MessageID: 42}}
			f.svc.perf = p
			f.perf.err = tc.runErr
			tm := f.sendTimer(t, 0, 0)
			if tc.name == "sent" {
				conv, err := inbox.CreateConversation(ctx, f.svc.db)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
					t.Fatal(err)
				}
				p.after = func() {
					if _, err := f.svc.db.ExecContext(ctx, `DELETE FROM conversations WHERE id=?`, conv); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.recover {
				if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET status='running' WHERE id=?`, tm.ID); err != nil {
					t.Fatal(err)
				}
				if err := f.svc.Recover(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if tc.lateBy > 0 {
					f.now = f.now.Add(tc.lateBy)
				}
				f.svc.fireDue(ctx)
			}
			if err := f.svc.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			f.svc.fireDue(ctx)
			got, err := f.svc.Get(ctx, tm.ID)
			if err != nil || got.Status != tc.status {
				t.Fatalf("timer=%+v err=%v", got, err)
			}
			if tc.lateBy > 0 || tc.recover {
				if f.perf.count() != 0 {
					t.Fatal("late or recovered occurrence was sent")
				}
			} else if f.perf.count() != 1 {
				t.Fatal("occurrence was not performed exactly once")
			}
			// The outcome is recorded in a fresh chat, not in the originating
			// conversation.
			if len(f.chats) != 1 {
				t.Fatalf("outcome chats: %v", f.notes)
			}
			text := f.lastChatText(t)
			if strings.Contains(text, "secret") {
				t.Fatalf("unsafe notification: %q", text)
			}
			if !strings.Contains(text, "[Timers](#/timers)") ||
				strings.Contains(text, "[Review](#/review)") != (tc.outcome == "held") {
				t.Fatalf("missing outcome navigation: %q", text)
			}
			var state, runAt string
			var delivered int
			if err := f.svc.db.QueryRowContext(ctx, `SELECT outcome,run_at,delivered FROM timer_outcomes WHERE timer_id=?`, tm.ID).Scan(&state, &runAt, &delivered); err != nil ||
				state != tc.outcome || runAt != tm.RunAt || delivered != 1 {
				t.Fatalf("handoff: %s %s %d %v", state, runAt, delivered, err)
			}
		})
	}
}

// TestOutcomeHandoffWaitsForTrigger preserves a handoff until the trigger can
// open its chat, across a restart, and delivers it exactly once then.
func TestOutcomeHandoffWaitsForTrigger(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.perf = &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: "sent", MessageID: 42}}
	tm := f.sendTimer(t, 0, 0)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
		t.Fatal(err)
	}
	// The trigger fails: the occurrence runs, but its outcome chat cannot be
	// opened, so the handoff waits.
	f.triggerErr = errors.New("no Back Office workspace")
	f.svc.fireDue(ctx)
	var delivered int
	if err := f.svc.db.QueryRowContext(ctx, `SELECT delivered FROM timer_outcomes WHERE timer_id=?`, tm.ID).Scan(&delivered); err != nil || delivered != 0 {
		t.Fatalf("failed trigger handoff: %d %v", delivered, err)
	}
	if len(f.chats) != 0 {
		t.Fatalf("chats opened while the trigger failed: %v", f.notes)
	}
	if _, err := f.svc.db.ExecContext(ctx, `DELETE FROM conversations WHERE id=?`, conv); err != nil {
		t.Fatal(err)
	}
	// A restart with the trigger still failing retries the handoff, not the
	// send.
	var seq int
	var name, path string
	if err := f.svc.db.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db, f.svc.perf, Options{Now: func() time.Time { return f.now }, Trigger: f.openChat})
	if err := svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT delivered FROM timer_outcomes WHERE timer_id=?`, tm.ID).Scan(&delivered); err != nil || delivered != 0 {
		t.Fatalf("restart handoff: %d %v", delivered, err)
	}
	if f.perf.count() != 1 {
		t.Fatalf("restart resent the send: %v", f.perf.calls)
	}
	// The trigger works again: one chat opens, exactly once.
	f.triggerErr = nil
	if err := svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.chats) != 1 {
		t.Fatalf("chats after recovery: %v", f.notes)
	}
	if err := db.QueryRowContext(ctx, `SELECT delivered FROM timer_outcomes WHERE timer_id=?`, tm.ID).Scan(&delivered); err != nil || delivered != 1 {
		t.Fatalf("delivered after recovery: %d %v", delivered, err)
	}
}

// TestDetachedReviewOffer checks that losing its offer chat does not execute
// or expire a review, and that recovery recreates just one offer.
func TestDetachedReviewOffer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	tm := f.sendTimer(t, 0, 0)
	f.now = f.now.Add(24 * time.Hour)
	f.svc.fireDue(ctx)
	if len(f.chats) != 1 {
		t.Fatalf("initial review offer missing: %v", f.notes)
	}
	if _, err := f.svc.db.Exec(`DELETE FROM inbox_messages WHERE conversation_id=?`, f.chats[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.Exec(`DELETE FROM conversations WHERE id=?`, f.chats[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.Exec(`UPDATE timers SET conversation_id='' WHERE id=?`, tm.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(MaxLate)
	f.triggerErr = errors.New("Back Office unavailable")
	restarted := New(f.svc.db, f.perf, f.svc.opts)
	if err := restarted.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Get(ctx, tm.ID)
	if err != nil || got.Status != StatusReview || got.ConversationID != "" || got.RunAt != tm.RunAt {
		t.Fatalf("detached review after failure: %+v (%v)", got, err)
	}
	if len(f.chats) != 1 || f.perf.count() != 0 {
		t.Fatalf("recovery while trigger unavailable: chats=%v calls=%d", f.chats, f.perf.count())
	}
	f.triggerErr = nil
	if !restarted.fireDue(ctx) || !restarted.fireDue(ctx) {
		t.Fatal("review recovery blocked due sweep")
	}
	got, err = restarted.Get(ctx, tm.ID)
	if err != nil || len(f.chats) != 2 || got.ConversationID != f.chats[1] ||
		got.Status != StatusReview || got.RunAt != tm.RunAt || got.Attempts != 0 || f.perf.count() != 0 {
		t.Fatalf("recovered timer=%+v err=%v chats=%v calls=%d", got, err, f.chats, f.perf.count())
	}
	if text := f.lastChatText(t); !strings.Contains(text, tm.RunAt) || !strings.Contains(text, "timer_discard") {
		t.Errorf("replacement offer lost its occurrence or decision: %q", text)
	}
}

// TestReviewRunMissingAfterClaim ensures a vanished result is not reported as
// a stale decision that can be handled as though nothing ran.
func TestReviewRunMissingAfterClaim(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	tm := f.sendTimer(t, 0, 0)
	f.now = f.now.Add(24 * time.Hour)
	f.svc.fireDue(ctx)
	if _, err := f.svc.db.Exec(`CREATE TRIGGER remove_finished_timer AFTER UPDATE OF status ON timers
		WHEN new.status='done' BEGIN DELETE FROM timers WHERE id=new.id; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RunReview(ctx, tm.ID); err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotInReview) {
		t.Fatalf("post-claim result error = %v", err)
	}
	if f.perf.count() != 1 {
		t.Fatalf("review executed %d times, want 1", f.perf.count())
	}
	if _, err := f.svc.RunReview(ctx, tm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pre-claim lookup error = %v, want ErrNotFound", err)
	}
}

// TestOutcomeHandoffRollback recovers an interrupted state-and-handoff write.
func TestOutcomeHandoffRollback(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.perf = &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: "sent", MessageID: 42}}
	tm := f.sendTimer(t, 0, 0)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `CREATE TRIGGER reject_outcome BEFORE INSERT ON timer_outcomes BEGIN SELECT RAISE(FAIL,'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	f.svc.fireDue(ctx)
	got, err := f.svc.Get(ctx, tm.ID)
	if err != nil || got.Status != StatusRunning {
		t.Fatalf("state committed without handoff: %+v %v", got, err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `DROP TRIGGER reject_outcome`); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = f.svc.Get(ctx, tm.ID)
	if err != nil || got.Status != StatusUncertain || f.perf.count() != 1 {
		t.Fatalf("recovery resent or lost state: %+v %v", got, err)
	}
	if len(f.chats) != 1 || !strings.Contains(f.lastChatText(t), "uncertain") {
		t.Fatalf("recovery notification: %v", f.notes)
	}
}

// TestReviewOfferWriteFailure stops the sweep until storage works again.
func TestReviewOfferWriteFailure(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	tm := f.sendTimer(t, 0, 0)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `CREATE TRIGGER reject_note BEFORE INSERT ON inbox_messages BEGIN SELECT RAISE(FAIL,'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(DefaultGrace + time.Second)
	if f.svc.fireDue(ctx) {
		t.Fatal("sweep did not report the failed offer")
	}
	got, err := f.svc.Get(ctx, tm.ID)
	if err != nil || got.Status != StatusPending || f.perf.count() != 0 {
		t.Fatalf("review offer was not rolled back: %+v %v", got, err)
	}
	if _, err := f.svc.db.ExecContext(ctx, `DROP TRIGGER reject_note`); err != nil {
		t.Fatal(err)
	}
	if !f.svc.fireDue(ctx) {
		t.Fatal("sweep did not recover")
	}
	got, err = f.svc.Get(ctx, tm.ID)
	if err != nil || got.Status != StatusReview || f.perf.count() != 0 {
		t.Fatalf("late occurrence was sent or not offered: %+v %v", got, err)
	}
	if len(f.chats) != 1 || !strings.Contains(f.lastChatText(t), "timer_run") {
		t.Fatalf("offer chat missing: %v", f.notes)
	}
}

// TestPendingOutcomeAfterRestart preserves and fires a pending occurrence once.
func TestPendingOutcomeAfterRestart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	conv, err := inbox.CreateConversation(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	tm := f.sendTimer(t, time.Minute, 0)
	if _, err := f.svc.db.ExecContext(ctx, `UPDATE timers SET conversation_id=? WHERE id=?`, conv, tm.ID); err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := f.svc.db.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := &trackingPerf{fakePerf: f.perf, outcome: Outcome{State: "sent", MessageID: 42}}
	svc := New(db, p, Options{Now: func() time.Time { return f.now }, Trigger: f.openChat})
	got, err := svc.Get(ctx, tm.ID)
	if err != nil || got.RunAt != tm.RunAt || got.Status != StatusPending {
		t.Fatalf("pending timer changed across restart: %+v %v", got, err)
	}
	f.now = f.now.Add(time.Minute)
	svc.fireDue(ctx)
	svc.fireDue(ctx)
	if len(f.chats) != 1 || p.count() != 1 {
		t.Fatalf("restart delivery: calls=%d chats=%v", p.count(), f.notes)
	}
}

// TestCreateValidation checks limits and what may be scheduled.
func TestCreateValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ok := CreateInput{ConversationID: "c", InstanceID: "mail", Operation: "send", Args: json.RawMessage(`{}`), Title: "t", RunAt: f.now.Add(time.Hour), CreatedBy: "agent"}
	mut := map[string]func(*CreateInput){
		"past":        func(c *CreateInput) { c.RunAt = f.now.Add(-time.Hour) },
		"far":         func(c *CreateInput) { c.RunAt = f.now.Add(2 * MaxHorizon) },
		"fast repeat": func(c *CreateInput) { c.EverySeconds = 10 },
		"not allowed": func(c *CreateInput) { c.Operation = "delete_everything" },
		"bad args":    func(c *CreateInput) { c.Args = json.RawMessage(`[1]`) },
		"no title":    func(c *CreateInput) { c.Title = " " },
		"bad creator": func(c *CreateInput) { c.CreatedBy = "plugin" },
		"empty text":  func(c *CreateInput) { c.InstanceID = ""; c.Text = "" },
	}
	for name, m := range mut {
		in := ok
		m(&in)
		if _, err := f.svc.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for i := 0; i < MaxPending; i++ {
		if _, err := f.svc.Create(ctx, ok); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Create(ctx, ok); !errors.Is(err, ErrTooMany) {
		t.Fatalf("cap: %v", err)
	}
}

// TestResolveLocalTime handles UTC defaults, daylight-saving gaps and folds,
// and the future scheduling window.
func TestResolveLocalTime(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	t.Run("UTC default", func(t *testing.T) {
		got, err := ResolveLocalTime("2026-01-01T13:00", "", "", now)
		if err != nil || got.TimeZone != "UTC" || !got.RunAt.Equal(now.Add(time.Hour)) || len(got.Candidates) != 1 {
			t.Fatalf("resolution = %+v, %v", got, err)
		}
	})
	t.Run("non-DST zone round trip", func(t *testing.T) {
		got, err := ResolveLocalTime("2026-01-02T09:30", "Asia/Kolkata", "", now)
		want := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
		if err != nil || got.TimeZone != "Asia/Kolkata" || len(got.Candidates) != 1 ||
			!got.RunAt.Equal(want) || got.RunAt.Format("2006-01-02T15:04") != got.LocalTime ||
			got.RunAt.Format("-07:00") != "+05:30" {
			t.Fatalf("resolution = %+v, %v", got, err)
		}
	})
	t.Run("invalid zone", func(t *testing.T) {
		if _, err := ResolveLocalTime("2026-01-01T13:00", "Not/A_Zone", "", now); !errors.Is(err, ErrInvalid) {
			t.Fatalf("zone error = %v", err)
		}
	})
	t.Run("DST gap", func(t *testing.T) {
		got, err := ResolveLocalTime("2026-03-08T02:30", "America/New_York", "", now)
		if !errors.Is(err, ErrLocalTimeGap) || len(got.Candidates) != 0 {
			t.Fatalf("gap resolution = %+v, %v", got, err)
		}
	})
	t.Run("DST fold requires choice", func(t *testing.T) {
		got, err := ResolveLocalTime("2026-11-01T01:30", "America/New_York", "", now)
		if !errors.Is(err, ErrLocalTimeAmbiguous) || len(got.Candidates) != 2 ||
			!strings.Contains(err.Error(), "2026-11-01T01:30:00-04:00") ||
			!strings.Contains(err.Error(), "2026-11-01T01:30:00-05:00") {
			t.Fatalf("fold resolution = %+v, %v", got, err)
		}
		first, err := ResolveLocalTime("2026-11-01T01:30", "America/New_York", "first", now)
		if err != nil || !first.RunAt.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
			t.Fatalf("first fold = %+v, %v", first, err)
		}
		second, err := ResolveLocalTime("2026-11-01T01:30", "America/New_York", "second", now)
		if err != nil || !second.RunAt.Equal(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)) {
			t.Fatalf("second fold = %+v, %v", second, err)
		}
	})
	t.Run("fold choice only applies to repeated times", func(t *testing.T) {
		if _, err := ResolveLocalTime("2026-01-01T13:00", "UTC", "first", now); !errors.Is(err, ErrInvalid) {
			t.Fatalf("fold error = %v", err)
		}
	})
	t.Run("future boundaries", func(t *testing.T) {
		for _, test := range []struct {
			local string
			want  error
		}{
			{"2026-01-01T12:00", ErrLocalTimeRange},
			{"2026-01-01T11:59", ErrLocalTimeRange},
			{"2027-01-02T12:00", nil},
			{"2027-01-03T12:00", ErrLocalTimeRange},
		} {
			_, err := ResolveLocalTime(test.local, "UTC", "", now)
			if test.want == nil && err != nil || test.want != nil && !errors.Is(err, test.want) {
				t.Errorf("%s: %v, want %v", test.local, err, test.want)
			}
		}
	})
	t.Run("strict local format", func(t *testing.T) {
		for _, local := range []string{"2026-01-01 13:00", "2026-01-01T13:00:00", "2026-02-30T13:00"} {
			if _, err := ResolveLocalTime(local, "UTC", "", now); !errors.Is(err, ErrInvalid) {
				t.Errorf("%q: %v", local, err)
			}
		}
	})
}

// TestCreateRechecksLocalFuture rejects times that became due after resolution
// while preserving the legacy timer's one-minute tolerance.
func TestCreateRechecksLocalFuture(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	resolved, err := f.svc.ResolveLocal("2030-01-01T12:01", "UTC", "")
	if err != nil {
		t.Fatal(err)
	}
	in := CreateInput{ConversationID: "c1", Text: "hello", Title: "Reminder", RunAt: resolved.RunAt,
		LocalTime: resolved.LocalTime, TimeZone: resolved.TimeZone, CreatedBy: "agent"}
	f.now = resolved.RunAt.Add(-time.Nanosecond)
	if _, err := f.svc.Create(ctx, in); err != nil {
		t.Fatalf("strictly future time = %v", err)
	}
	for _, delay := range []time.Duration{0, 30 * time.Second} {
		f.now = resolved.RunAt.Add(delay)
		if _, err := f.svc.Create(ctx, in); !errors.Is(err, ErrLocalTimeRange) {
			t.Fatalf("local time %v after due = %v", delay, err)
		}
	}
	in.LocalTime, in.TimeZone = "", ""
	if _, err := f.svc.Create(ctx, in); err != nil {
		t.Fatalf("legacy timer tolerance changed: %v", err)
	}
	f.now = resolved.RunAt.Add(-time.Second)
	f.svc.perf = &advancingPreparer{fakePerf: f.perf, advance: func() { f.now = resolved.RunAt }}
	in.InstanceID, in.Operation, in.Args = "mail", "send", json.RawMessage(`{}`)
	in.LocalTime, in.TimeZone = resolved.LocalTime, resolved.TimeZone
	if _, err := f.svc.Create(ctx, in); !errors.Is(err, ErrLocalTimeRange) {
		t.Fatalf("time became due during preparation: %v", err)
	}
	var count int
	if err := f.svc.db.QueryRowContext(ctx, `SELECT count(*) FROM timers`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expired timer was stored: count=%d, err=%v", count, err)
	}
}

// TestLocalMetadataPersists checks the selected UTC instant and its wall-time
// metadata survive reopening while inconsistent metadata is rejected.
func TestLocalMetadataPersists(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	resolved, err := f.svc.ResolveLocal("2030-11-03T01:30", "America/New_York", "second")
	if err != nil {
		t.Fatal(err)
	}
	in := CreateInput{ConversationID: "c1", Text: "hello", Title: "Reminder", RunAt: resolved.RunAt,
		LocalTime: resolved.LocalTime, TimeZone: resolved.TimeZone, CreatedBy: "agent"}
	bad := in
	bad.LocalTime = "2030-11-03T02:30"
	if _, err := f.svc.Create(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched metadata = %v", err)
	}
	saved, err := f.svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	path, err := storage.DatabasePath(ctx, f.svc.db)
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reopened := New(db, nil, Options{Now: func() time.Time { return f.now }})
	got, err := reopened.Get(ctx, saved.ID)
	if err != nil || got.LocalTime != "2030-11-03T01:30" || got.TimeZone != "America/New_York" ||
		got.RunAt != "2030-11-03T06:30:00Z" {
		t.Fatalf("reopened timer = %+v, %v", got, err)
	}
}

// TestCancelAndRecover checks cancelling and crash recovery.
func TestCancelAndRecover(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm := f.sendTimer(t, 0, 0)
	if err := f.svc.Cancel(ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 0 {
		t.Fatal("cancelled timer ran")
	}
	if err := f.svc.Cancel(ctx, tm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double cancel: %v", err)
	}
	r := f.sendTimer(t, 0, 0)
	_, _ = f.svc.db.Exec(`UPDATE timers SET status = 'running' WHERE id = ?`, r.ID)
	if err := f.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, r.ID); got.Status != StatusUncertain {
		t.Fatalf("recover: %s", got.Status)
	}
}

// TestRunLoopFires checks the real loop picks up a due timer.
func TestRunLoopFires(t *testing.T) {
	f := newFixture(t)
	f.now = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)
	f.sendTimer(t, 0, 0)
	for i := 0; i < 100 && f.perf.count() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if f.perf.count() != 1 {
		t.Fatal("loop did not fire the timer")
	}
}
