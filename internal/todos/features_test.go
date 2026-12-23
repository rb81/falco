// Tests for the To-do features: moving a task between groups, archiving and
// restoring through an edit, recurrence expansion, task-native reminders, the
// prerequisite done count and the owner/priority filters.
package todos

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/content"
	"falco/internal/storage"
)

// newClockService opens a service whose clock the test can move, so reminder
// and recurrence times are deterministic.
func newClockService(t *testing.T) (*Service, *content.Store, *time.Time) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cs := content.New(db)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := New(db, Options{Content: cs, Now: func() time.Time { return now }})
	return s, cs, &now
}

// TestMoveTaskToGroup covers moving a task to another group: appended at the
// end of the target order, prerequisites cleared (same-group rule), reverse
// links dropped, index kept, and the refusals.
func TestMoveTaskToGroup(t *testing.T) {
	ctx := context.Background()
	s, cs, _ := newClockService(t)
	g1, _ := s.CreateGroup(ctx, "One", "")
	g2, _ := s.CreateGroup(ctx, "Two", "")
	g3, _ := s.CreateGroup(ctx, "Archived", "")
	if _, err := s.ArchiveGroup(ctx, g3.ID); err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateTask(ctx, TaskInput{GroupID: g1.ID, Title: "A"})
	b, _ := s.CreateTask(ctx, TaskInput{GroupID: g1.ID, Title: "B", Prereqs: []string{a.ID}})
	c, _ := s.CreateTask(ctx, TaskInput{GroupID: g1.ID, Title: "C", Prereqs: []string{b.ID}})
	x, _ := s.CreateTask(ctx, TaskInput{GroupID: g2.ID, Title: "X"})

	search := func(q string) []string {
		t.Helper()
		hits, err := cs.Search(ctx, q, content.Scope{}, []string{Kind}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, h := range hits {
			info, err := cs.Info(ctx, h.ItemID)
			if err != nil {
				t.Fatal(err)
			}
			refs = append(refs, info.Item.Ref)
		}
		return refs
	}

	// Move b into g2: prereqs cleared, reverse link from c dropped, appended
	// after x, still indexed.
	g2id := g2.ID
	moved, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g2id})
	if err != nil {
		t.Fatal(err)
	}
	if moved.GroupID != g2.ID || len(moved.Prereqs) != 0 || moved.SortOrder != x.SortOrder+1 {
		t.Fatalf("moved task: %+v", moved)
	}
	cg, err := s.GetTask(ctx, c.ID)
	if err != nil || len(cg.Prereqs) != 0 {
		t.Fatalf("reverse link from the old group must be dropped: %+v %v", cg, err)
	}
	list1, _ := s.ListTasks(ctx, g1.ID, ListQuery{})
	list2, _ := s.ListTasks(ctx, g2.ID, ListQuery{})
	if list1.Total != 2 || list2.Total != 2 || list2.Tasks[1].ID != b.ID {
		t.Fatalf("lists after move: g1=%d g2=%d", list1.Total, list2.Total)
	}
	if got := search("B"); len(got) != 1 || got[0] != taskRef(b.ID) {
		t.Fatalf("moved task stays indexed: %v", got)
	}

	// Moving to the same group is a no-op and keeps prerequisites.
	st := StatusInProgress
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g2id, Status: &st}); err != nil {
		t.Fatal(err)
	}
	// Moving with a prereq from the old group is refused (cross-group).
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g1.ID, Prereqs: &[]string{a.ID}}); err != nil {
		t.Fatal(err) // a is in g1, the target: valid
	}
	ba, _ := s.GetTask(ctx, b.ID)
	if ba.GroupID != g1.ID || len(ba.Prereqs) != 1 || ba.Prereqs[0] != a.ID {
		t.Fatalf("move with new prereqs: %+v", ba)
	}
	// A prereq of another group in the target is refused.
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g2id, Prereqs: &[]string{a.ID}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cross-group prereq on move: %v", err)
	}
	// Refusals: unknown target, archived target, bad id.
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: strPtr(strings.Repeat("d", 32))}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown target: %v", err)
	}
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g3.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("archived target: %v", err)
	}
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: strPtr("nope")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad target id: %v", err)
	}
	// A stale guard still applies to a move.
	stale := b.UpdatedAt.Add(-time.Hour)
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{GroupID: &g2id, ExpectedUpdatedAt: stale}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale move: %v", err)
	}
	// Moving an archived task keeps its own archived flag.
	if _, err := s.ArchiveTask(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, a.ID, TaskPatch{GroupID: &g2id}); err != nil {
		t.Fatal(err)
	}
	ag, _ := s.GetTask(ctx, a.ID)
	if !ag.Archived || ag.GroupID != g2.ID {
		t.Fatalf("archived move: %+v", ag)
	}
	if got := search("A"); len(got) != 0 {
		t.Fatalf("archived task must leave the index even after a move: %v", got)
	}
}

// TestArchiveViaEdit covers the reversible archive through a patch, for tasks
// and groups: editing un-archives, which closes the loop without a separate
// restore call.
func TestArchiveViaEdit(t *testing.T) {
	ctx := context.Background()
	s, cs, _ := newClockService(t)
	g, _ := s.CreateGroup(ctx, "G", "desc")
	t1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Task one"})

	search := func(q string) int {
		t.Helper()
		hits, err := cs.Search(ctx, q, content.Scope{}, []string{Kind}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(hits)
	}

	yes, no := true, false
	// Archive the task through the patch.
	got, err := s.UpdateTask(ctx, t1.ID, TaskPatch{Archived: &yes})
	if err != nil || !got.Archived {
		t.Fatalf("archive via patch: %+v %v", got, err)
	}
	list, _ := s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 0 {
		t.Fatalf("archived via patch must hide: %+v", list)
	}
	if n := search("Task one"); n != 0 {
		t.Fatalf("archived task left the index: %d", n)
	}
	// Editing again un-archives it.
	got, err = s.UpdateTask(ctx, t1.ID, TaskPatch{Archived: &no, Description: strPtr("d")})
	if err != nil || got.Archived || got.Description != "d" {
		t.Fatalf("restore via patch: %+v %v", got, err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 1 {
		t.Fatalf("restored via patch must show: %+v", list)
	}
	if n := search("Task one"); n != 1 {
		t.Fatalf("restored task back in the index: %d", n)
	}
	// Same loop for the group, including the active-cap conflict on restore.
	s.maxActiveGroups = 1
	if _, err := s.UpdateGroup(ctx, g.ID, GroupPatch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	gl, _ := s.ListGroups(ctx, ListQuery{})
	if gl.Total != 0 {
		t.Fatalf("group archived via patch must hide: %+v", gl)
	}
	g2, err := s.CreateGroup(ctx, "H", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateGroup(ctx, g.ID, GroupPatch{Archived: &no}); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore over the active cap must conflict: %v", err)
	}
	s.maxActiveGroups = 100
	if _, err := s.UpdateGroup(ctx, g.ID, GroupPatch{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	gl, _ = s.ListGroups(ctx, ListQuery{})
	if gl.Total != 2 {
		t.Fatalf("group restored via patch: %+v", gl)
	}
	if n := search("desc"); n != 1 {
		t.Fatalf("restored group back in the index: %d", n)
	}
	_ = g2
}

// TestRecurringCompletion covers spawning the next occurrence when a recurring
// task is completed: the rule step in the task's zone, past occurrences
// skipped, fields and prerequisites copied, and the cap behaviour.
func TestRecurringCompletion(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newClockService(t)
	g, _ := s.CreateGroup(ctx, "G", "")

	daily := RecurrenceDaily
	due := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC) // before now (12:00)
	base, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Standup", Description: "daily sync", Owner: "Ann", Priority: PriorityHigh, DueAt: due, DueZone: "UTC", Recurrence: daily, RemindBefore: 30})
	p1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Prep"})
	if _, err := s.UpdateTask(ctx, base.ID, TaskPatch{Prereqs: &[]string{p1.ID}}); err != nil {
		t.Fatal(err)
	}

	done := StatusCompleted
	if _, err := s.UpdateTask(ctx, base.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	// base (completed) + p1 + the spawned occurrence.
	list, _ := s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 3 {
		t.Fatalf("completion must spawn the next occurrence: %+v", list)
	}
	var next Task
	for _, x := range list.Tasks {
		if x.ID != base.ID {
			next = x
		}
	}
	if next.ID == "" || next.Status != StatusOpen || next.Recurrence != daily || next.RemindBefore != 30 ||
		next.Title != "Standup" || next.Owner != "Ann" || next.Priority != PriorityHigh || len(next.Prereqs) != 1 {
		t.Fatalf("next occurrence: %+v", next)
	}
	// Due advanced one day (the 23rd 09:00 occurrence is past, so the next is
	// the 24th), prereq copied, appended after the others.
	want := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if next.DueAt.Compare(want) != 0 {
		t.Fatalf("next due = %v, want %v", next.DueAt, want)
	}
	if next.SortOrder <= p1.SortOrder {
		t.Fatalf("next occurrence appended at the end: %+v", next)
	}
	// Reopening and completing again spawns another one; completing a one-off
	// task spawns nothing.
	open := StatusOpen
	if _, err := s.UpdateTask(ctx, base.ID, TaskPatch{Status: &open}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, base.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 4 {
		t.Fatalf("second completion spawns a second occurrence: %+v", list)
	}
	one, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "One-off"})
	if _, err := s.UpdateTask(ctx, one.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 5 {
		t.Fatalf("one-off completion must not spawn: %+v", list)
	}

	// Weekly and the monthly clamp, resolved in the task's zone.
	weekly := RecurrenceWeekly
	wd := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) // a Sunday, in the past
	w, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Weekly", DueAt: wd, Recurrence: weekly})
	if _, err := s.UpdateTask(ctx, w.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	monthly := RecurrenceMonthly
	md := time.Date(2027, 1, 31, 8, 0, 0, 0, time.UTC)
	m, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Monthly", DueAt: md, DueZone: "UTC", Recurrence: monthly})
	if _, err := s.UpdateTask(ctx, m.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Query: "Weekly", Status: StatusOpen})
	if list.Total != 1 || list.Tasks[0].DueAt.Compare(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)) != 0 {
		t.Fatalf("weekly next: %+v", list.Tasks)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Query: "Monthly", Status: StatusOpen})
	if list.Total != 1 || list.Tasks[0].DueAt.Compare(time.Date(2027, 2, 28, 8, 0, 0, 0, time.UTC)) != 0 {
		t.Fatalf("monthly clamp (Jan 31 -> Feb 28): %+v", list.Tasks)
	}

	// At the task cap the completion stands but nothing is spawned.
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Archived: All})
	s.maxTotalTasks = list.Total + 1 // room for exactly one more task
	r := RecurrenceDaily
	rd := time.Date(2027, 3, 1, 9, 0, 0, 0, time.UTC)
	capped, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Capped", DueAt: rd, Recurrence: r})
	if _, err := s.UpdateTask(ctx, capped.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Archived: All})
	if list.Total != s.maxTotalTasks {
		t.Fatalf("cap: completion stands, no spawn: total=%d cap=%d", list.Total, s.maxTotalTasks)
	}
	s.maxTotalTasks = MaxTotalTasks // re-open for the validation checks below
	// Bad rules and offsets are refused.
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", Recurrence: "hourly"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad recurrence: %v", err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", RemindBefore: -5}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative remind: %v", err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", RemindBefore: MaxRemindBeforeMinutes + 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("huge remind: %v", err)
	}
	// A reminder needs a due time: refused on create and when the due is cleared.
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", RemindBefore: 30}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reminder without due on create: %v", err)
	}
	nd, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "With due", DueAt: time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC), RemindBefore: 30})
	zero := time.Time{}
	if _, err := s.UpdateTask(ctx, nd.ID, TaskPatch{DueAt: &zero}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("clearing the due with a reminder set must be refused: %v", err)
	}
	r0 := 0
	if _, err := s.UpdateTask(ctx, nd.ID, TaskPatch{DueAt: &zero, RemindBefore: &r0}); err != nil {
		t.Fatalf("clearing due together with the reminder: %v", err)
	}
	got, _ := s.GetTask(ctx, nd.ID)
	if !got.DueAt.IsZero() || got.RemindBefore != 0 {
		t.Fatalf("due and reminder cleared: %+v", got)
	}
}

// TestReminders covers the task-native reminder poller: it fires once when due
// minus the offset passes, skips archived and completed tasks, and re-arms
// when the due time changes.
func TestReminders(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	var fired []string
	s := New(db, Options{
		Now: func() time.Time { return now },
		Remind: func(_ context.Context, tk Task) error {
			fired = append(fired, tk.ID)
			return nil
		},
	})
	g, _ := s.CreateGroup(ctx, "G", "")
	due := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	t1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Soon", DueAt: due, RemindBefore: 60})
	t2, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "No reminder", DueAt: due})
	t3, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Later", DueAt: due.Add(48 * time.Hour), RemindBefore: 60})

	// At 10:00 the 60-minute reminder for the 12:00 task is not due yet.
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 0 {
		t.Fatalf("fired too early: %v", fired)
	}
	// At 11:00 it fires, exactly once.
	now = time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 1 || fired[0] != t1.ID {
		t.Fatalf("reminder fired: %v", fired)
	}
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 1 {
		t.Fatalf("reminder must fire once: %v", fired)
	}
	// Changing the due time re-arms it: the new due is 2027-01-02 12:00, so the
	// 60-minute reminder comes due at 11:00.
	newDue := due.Add(24 * time.Hour)
	if _, err := s.UpdateTask(ctx, t1.ID, TaskPatch{DueAt: &newDue}); err != nil {
		t.Fatal(err)
	}
	now = time.Date(2027, 1, 2, 10, 59, 0, 0, time.UTC)
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 1 {
		t.Fatalf("not yet due after re-arm: %v", fired)
	}
	now = time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC)
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 2 || fired[1] != t1.ID {
		t.Fatalf("re-armed reminder fired: %v", fired)
	}
	// Completed and archived tasks never fire.
	done := StatusCompleted
	if _, err := s.UpdateTask(ctx, t3.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ArchiveTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	now = time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fired) != 2 {
		t.Fatalf("completed/archived must not fire: %v", fired)
	}
	// A failed hook leaves the task armed.
	s2 := New(db, Options{Now: func() time.Time { return now }, Remind: func(context.Context, Task) error { return errors.New("nope") }})
	t4, _ := s2.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Retry", DueAt: now.Add(-time.Hour), RemindBefore: 1})
	if err := s2.fireReminders(ctx); err == nil {
		t.Fatal("hook failure must be reported")
	}
	var sent int
	if err := db.QueryRowContext(ctx, `SELECT reminder_sent FROM todo_tasks WHERE id = ?`, t4.ID).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 0 {
		t.Fatal("failed delivery must stay armed")
	}
}

// TestReminderClaimRaces covers the claim-before-deliver order of the reminder
// sweep: the task is already marked sent when the hook runs, a re-arm that
// lands during the hook survives instead of being overwritten by a stale
// mark, a failed hook disarms its own claim so the next sweep retries, and
// the sent-mark leaves updated_at alone so an edit holding the version from
// before the reminder does not get a spurious conflict.
func TestReminderClaimRaces(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	var s *Service
	var fired []string
	sentDuringHook := map[string]int{}
	rearmID := "" // task the hook re-arms once, mid-delivery
	failID := ""  // task whose first delivery fails
	failOnce := map[string]bool{}
	s = New(db, Options{
		Now: func() time.Time { return now },
		Remind: func(_ context.Context, tk Task) error {
			fired = append(fired, tk.ID)
			var sent int
			if err := db.QueryRowContext(ctx, `SELECT reminder_sent FROM todo_tasks WHERE id = ?`, tk.ID).Scan(&sent); err != nil {
				return err
			}
			sentDuringHook[tk.ID] = sent
			if tk.ID == rearmID {
				// A concurrent edit that re-arms the reminder while the hook
				// is running: the new due time is already due.
				rearmID = ""
				newDue := now
				if _, err := s.UpdateTask(ctx, tk.ID, TaskPatch{DueAt: &newDue}); err != nil {
					return err
				}
			}
			if tk.ID == failID && !failOnce[tk.ID] {
				failOnce[tk.ID] = true
				return errors.New("delivery failed")
			}
			return nil
		},
	})
	g, _ := s.CreateGroup(ctx, "G", "")
	due := now.Add(-time.Hour) // every reminder below is long due
	ta, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "A", DueAt: due, RemindBefore: 30})
	tb, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "B", DueAt: due, RemindBefore: 30})
	tc, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "C", DueAt: due, RemindBefore: 30})
	beforeB, _ := s.GetTask(ctx, tb.ID)
	rearmID = ta.ID
	failID = tc.ID

	if err := s.fireReminders(ctx); err == nil {
		t.Fatal("the failed delivery must be reported")
	}
	// Every hook ran with its task already claimed.
	for _, id := range []string{ta.ID, tb.ID, tc.ID} {
		if sentDuringHook[id] != 1 {
			t.Fatalf("task %s was not claimed before the hook (sent=%d)", id, sentDuringHook[id])
		}
	}
	// The failed delivery disarmed its own claim: still armed.
	var sent int
	if err := db.QueryRowContext(ctx, `SELECT reminder_sent FROM todo_tasks WHERE id = ?`, tc.ID).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 0 {
		t.Fatal("failed delivery must stay armed")
	}
	// The re-arm that landed during the hook survived: the next sweep fires
	// the new nudge for A and retries C, but not the already-sent B.
	if err := s.fireReminders(ctx); err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, id := range fired {
		count[id]++
	}
	if count[ta.ID] != 2 || count[tb.ID] != 1 || count[tc.ID] != 2 {
		t.Fatalf("re-arm or retry lost: %v", count)
	}
	// The sent-mark did not bump updated_at, so an edit holding the version
	// from before the reminders still applies instead of conflicting.
	afterB, _ := s.GetTask(ctx, tb.ID)
	if !afterB.UpdatedAt.Equal(beforeB.UpdatedAt) {
		t.Fatalf("sent-mark bumped updated_at: %v -> %v", beforeB.UpdatedAt, afterB.UpdatedAt)
	}
	title := "B renamed"
	if _, err := s.UpdateTask(ctx, tb.ID, TaskPatch{Title: &title, ExpectedUpdatedAt: beforeB.UpdatedAt}); err != nil {
		t.Fatalf("edit with the pre-reminder version must not conflict: %v", err)
	}
}

// TestOwnerPriorityFiltersAndPrereqCount covers the extra list filters and the
// "x of y done" prerequisite readout.
func TestOwnerPriorityFiltersAndPrereqCount(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newClockService(t)
	g, _ := s.CreateGroup(ctx, "G", "")
	a, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "A", Owner: "Ann", Priority: PriorityHigh})
	b, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "B", Owner: "Bob", Priority: PriorityLow})
	done := StatusCompleted
	if _, err := s.UpdateTask(ctx, a.ID, TaskPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	c, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "C", Prereqs: []string{a.ID, b.ID}})

	list, err := s.ListTasks(ctx, g.ID, ListQuery{Owner: "ann"}) // ASCII case-insensitive
	if err != nil || list.Total != 1 || list.Tasks[0].ID != a.ID {
		t.Fatalf("owner filter: %+v %v", list, err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Priority: PriorityLow})
	if list.Total != 1 || list.Tasks[0].ID != b.ID {
		t.Fatalf("priority filter: %+v", list)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{Owner: "Ann", Priority: PriorityHigh})
	if list.Total != 1 {
		t.Fatalf("combined filters: %+v", list)
	}
	if _, err := s.ListTasks(ctx, g.ID, ListQuery{Priority: "urgent"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad priority filter: %v", err)
	}
	if _, err := s.ListTasks(ctx, g.ID, ListQuery{Owner: strings.Repeat("x", MaxOwnerRunes+1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized owner filter: %v", err)
	}
	// The done count: a is completed, b is open, so c is "1 of 2 done".
	got, err := s.GetTask(ctx, c.ID)
	if err != nil || len(got.Prereqs) != 2 || got.PrereqsDone != 1 {
		t.Fatalf("prereq readout: %+v %v", got, err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	for _, x := range list.Tasks {
		if x.ID == c.ID && (x.PrereqsDone != 1 || len(x.Prereqs) != 2) {
			t.Fatalf("list readout: %+v", x)
		}
	}
}
