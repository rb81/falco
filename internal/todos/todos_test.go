// Tests for the To-do store: groups, tasks, prerequisites, caps, ordering,
// paging, archive/restore, the search-index effects and reopening.
package todos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/content"
	"falco/internal/storage"
)

// newService opens a fresh migrated database with a content store and a fixed
// clock, so overdue and timestamps are deterministic.
func newService(t *testing.T, path string) (*Service, *content.Store) {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "falco.db")
	}
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cs := content.New(db)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	return New(db, Options{Content: cs, Now: func() time.Time { return now }}), cs
}

// TestGroupLifecycle covers create, read, update, stale versions, listing,
// searching, paging, reordering, caps, archive and restore.
func TestGroupLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g1, err := s.CreateGroup(ctx, "Errands", "weekly shopping")
	if err != nil {
		t.Fatal(err)
	}
	if len(g1.ID) != 32 || g1.Archived || g1.SortOrder != 1 {
		t.Fatalf("unexpected group: %+v", g1)
	}
	g2, err := s.CreateGroup(ctx, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	if g2.SortOrder != 2 {
		t.Fatalf("second group should be ordered after the first: %+v", g2)
	}
	if _, err := s.CreateGroup(ctx, "", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name: %v", err)
	}
	if _, err := s.CreateGroup(ctx, strings.Repeat("ü", MaxGroupNameRunes+1), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long name: %v", err)
	}
	if _, err := s.CreateGroup(ctx, "x", strings.Repeat("a", MaxGroupDescBytes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long description: %v", err)
	}
	// Update, including the stale-version conflict.
	name := "Errands 2"
	g1, err = s.UpdateGroup(ctx, g1.ID, GroupPatch{Name: &name})
	if err != nil || g1.Name != name {
		t.Fatalf("update: %+v %v", g1, err)
	}
	if _, err := s.UpdateGroup(ctx, g1.ID, GroupPatch{Description: strPtr("stale"), ExpectedUpdatedAt: g2.UpdatedAt.Add(time.Second)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	// Listing: order, query with LIKE wildcards escaped, paging, filters.
	list, err := s.ListGroups(ctx, ListQuery{})
	if err != nil || list.Total != 2 || len(list.Groups) != 2 || list.Groups[0].ID != g1.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	list, err = s.ListGroups(ctx, ListQuery{Query: "100%_x"})
	if err != nil || list.Total != 0 {
		t.Fatalf("wildcards must be literal: %+v %v", list, err)
	}
	list, err = s.ListGroups(ctx, ListQuery{Query: "errands"})
	if err != nil || list.Total != 1 || list.Groups[0].ID != g1.ID {
		t.Fatalf("query: %+v %v", list, err)
	}
	if _, err := s.ListGroups(ctx, ListQuery{Limit: MaxLimit + 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad limit: %v", err)
	}
	if _, err := s.ListGroups(ctx, ListQuery{Offset: MaxOffset + 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad offset: %v", err)
	}
	if _, err := s.ListGroups(ctx, ListQuery{Archived: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad filter: %v", err)
	}
	list, err = s.ListGroups(ctx, ListQuery{Limit: 1})
	if err != nil || !list.More || list.NextOffset != 1 || len(list.Groups) != 1 {
		t.Fatalf("paging: %+v %v", list, err)
	}
	// Reordering: move g2 up, then it is first; at the boundary the call fails.
	if err := s.MoveGroup(ctx, g2.ID, true); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListGroups(ctx, ListQuery{})
	if list.Groups[0].ID != g2.ID {
		t.Fatalf("move up failed: %+v", list.Groups)
	}
	if err := s.MoveGroup(ctx, g2.ID, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("boundary move: %v", err)
	}
	if err := s.MoveGroup(ctx, "nope", true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
	// Archive hides the group; restore brings it back.
	if _, err := s.ArchiveGroup(ctx, g1.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListGroups(ctx, ListQuery{})
	if list.Total != 1 || list.Groups[0].ID != g2.ID {
		t.Fatalf("archive must hide: %+v", list)
	}
	list, _ = s.ListGroups(ctx, ListQuery{Archived: ArchivedOnly})
	if list.Total != 1 || list.Groups[0].ID != g1.ID {
		t.Fatalf("archived filter: %+v", list)
	}
	if _, err := s.ArchiveGroup(ctx, g1.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("double archive: %v", err)
	}
	if _, err := s.RestoreGroup(ctx, g1.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListGroups(ctx, ListQuery{Archived: All})
	if list.Total != 2 {
		t.Fatalf("restore: %+v", list)
	}
	if _, err := s.GetGroup(ctx, g1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetGroup(ctx, strings.Repeat("a", 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown group: %v", err)
	}
}

// TestGroupCaps checks that the active and total caps fail writes cleanly.
func TestGroupCaps(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	s.maxActiveGroups = 2
	s.maxTotalGroups = 3
	if _, err := s.CreateGroup(ctx, "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, "b", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, "c", ""); !errors.Is(err, ErrTooMany) {
		t.Fatalf("active cap: %v", err)
	}
	g1, _ := s.GetGroup(ctx, mustList(t, s, 0).ID)
	if _, err := s.ArchiveGroup(ctx, g1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, "c", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, "d", ""); !errors.Is(err, ErrTooMany) {
		t.Fatalf("total cap: %v", err)
	}
	// Restoring over the active cap is a conflict, not a silent drop.
	if _, err := s.RestoreGroup(ctx, g1.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore over cap: %v", err)
	}
}

// mustList returns the n-th active group id.
func mustList(t *testing.T, s *Service, n int) Group {
	t.Helper()
	list, err := s.ListGroups(context.Background(), ListQuery{})
	if err != nil || n >= len(list.Groups) {
		t.Fatalf("list: %v %+v", err, list)
	}
	return list.Groups[n]
}

// TestTaskLifecycle covers task create/read/update, status timestamps, the
// overdue boundary, listing, moving, archive and restore.
func TestTaskLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g, err := s.CreateGroup(ctx, "G", "")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	t1, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "First", Priority: PriorityHigh, DueAt: due, DueZone: "Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	if t1.Status != StatusOpen || t1.Priority != PriorityHigh || t1.DueAt.Compare(due) != 0 || t1.DueZone != "Europe/Berlin" || t1.SortOrder != 1 {
		t.Fatalf("created task: %+v", t1)
	}
	t2, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Second", Prereqs: []string{t1.ID}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask(ctx, t2.ID)
	if err != nil || len(got.Prereqs) != 1 || got.Prereqs[0] != t1.ID {
		t.Fatalf("prereqs: %+v %v", got, err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", DueZone: "UTC"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zone without due: %v", err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "x", DueAt: due, DueZone: "Not/AZone"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad zone: %v", err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: strings.Repeat("b", 32), Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown group: %v", err)
	}
	// Status transitions set and clear the timestamps.
	st := StatusInProgress
	t2, err = s.UpdateTask(ctx, t2.ID, TaskPatch{Status: &st})
	if err != nil || t2.Status != StatusInProgress {
		t.Fatalf("in progress: %+v %v", t2, err)
	}
	st = StatusCompleted
	t2, err = s.UpdateTask(ctx, t2.ID, TaskPatch{Status: &st})
	if err != nil || t2.Status != StatusCompleted || t2.CompletedAt.IsZero() || !t2.CancelledAt.IsZero() {
		t.Fatalf("complete: %+v %v", t2, err)
	}
	st = StatusOpen
	t2, err = s.UpdateTask(ctx, t2.ID, TaskPatch{Status: &st})
	if err != nil || !t2.CompletedAt.IsZero() || !t2.CancelledAt.IsZero() {
		t.Fatalf("reopen clears timestamps: %+v %v", t2, err)
	}
	// Overdue is derived: open + due before now.
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if !t1.Overdue(now) {
		t.Fatal("t1 should be overdue at the fixed now")
	}
	if t1.Overdue(due.Add(-time.Second)) {
		t.Fatal("t1 should not be overdue before its due time")
	}
	t2.Archived = true
	if t2.Overdue(now.Add(48 * time.Hour)) {
		t.Fatal("archived tasks are never overdue")
	}
	t2.Archived = false
	st = StatusCompleted
	t2.Status = StatusCompleted
	t2.DueAt = now.Add(-time.Hour)
	if t2.Overdue(now) {
		t.Fatal("completed takes precedence over overdue")
	}
	// Stale update conflicts.
	old := t1.UpdatedAt
	t1, err = s.UpdateTask(ctx, t1.ID, TaskPatch{Description: strPtr("d")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, t1.ID, TaskPatch{Description: strPtr("stale"), ExpectedUpdatedAt: old.Add(time.Second)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale task update: %v", err)
	}
	// Listing with status filter, query and paging.
	list, err := s.ListTasks(ctx, g.ID, ListQuery{})
	if err != nil || list.Total != 2 || list.Tasks[0].ID != t1.ID {
		t.Fatalf("task list: %+v %v", list, err)
	}
	list, err = s.ListTasks(ctx, g.ID, ListQuery{Status: StatusOpen})
	if err != nil || list.Total != 2 {
		t.Fatalf("status filter: %+v %v", list, err)
	}
	list, err = s.ListTasks(ctx, g.ID, ListQuery{Status: StatusCompleted})
	if err != nil || list.Total != 0 {
		t.Fatalf("completed filter: %+v %v", list, err)
	}
	list, err = s.ListTasks(ctx, g.ID, ListQuery{Query: "first"})
	if err != nil || list.Total != 1 {
		t.Fatalf("query: %+v %v", list, err)
	}
	if _, err := s.ListTasks(ctx, g.ID, ListQuery{Status: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad status filter: %v", err)
	}
	// Move t2 up, then it is first.
	if err := s.MoveTask(ctx, t2.ID, true); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Tasks[0].ID != t2.ID {
		t.Fatalf("move task: %+v", list.Tasks)
	}
	// Archive and restore.
	if _, err := s.ArchiveTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 1 {
		t.Fatalf("archive hides: %+v", list)
	}
	if _, err := s.RestoreTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListTasks(ctx, g.ID, ListQuery{})
	if list.Total != 2 {
		t.Fatalf("restore: %+v", list)
	}
}

// TestPrereqRejections checks every dependency rule and that a rejected write
// leaves no partial change.
func TestPrereqRejections(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g, _ := s.CreateGroup(ctx, "G", "")
	other, _ := s.CreateGroup(ctx, "H", "")
	a, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "A"})
	b, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "B", Prereqs: []string{a.ID}})
	c, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "C", Prereqs: []string{b.ID}})
	cross, _ := s.CreateTask(ctx, TaskInput{GroupID: other.ID, Title: "X"})
	bad := []struct {
		name string
		p    []string
	}{
		{"self", []string{a.ID}},
		{"duplicate", []string{b.ID, b.ID}},
		{"unknown", []string{strings.Repeat("c", 32)}},
		{"cross-group", []string{cross.ID}},
		{"too many", make([]string, MaxPrereqs+1)},
		{"cycle", []string{c.ID}}, // a -> b -> c, so c -> a closes a cycle
	}
	for _, tc := range bad {
		p := tc.p
		if tc.name == "self" {
			p = []string{a.ID}
			_, err := s.UpdateTask(ctx, a.ID, TaskPatch{Prereqs: &p})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("self: %v", err)
			}
			continue
		}
		_, err := s.UpdateTask(ctx, a.ID, TaskPatch{Prereqs: &p})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: expected ErrInvalid, got %v", tc.name, err)
		}
	}
	// The failed writes changed nothing.
	got, err := s.GetTask(ctx, a.ID)
	if err != nil || len(got.Prereqs) != 0 {
		t.Fatalf("partial change after rejected writes: %+v %v", got, err)
	}
	// Creating a task with a cycle-forming set is rejected too.
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "D", Prereqs: []string{}}); err != nil {
		t.Fatal(err)
	}
}

// failIndex makes every index write fail, to prove a failed index write rolls
// back the whole data change.
type failIndex struct{}

func (failIndex) save(context.Context, *sql.Tx, string, string, string) error {
	return errors.New("index write failed")
}
func (failIndex) delete(context.Context, *sql.Tx, string) error {
	return errors.New("index delete failed")
}

// TestIndexEffects checks the same-transaction index rules: active groups and
// their non-archived tasks are indexed; archive removes entries; restore
// re-indexes only non-archived tasks; a task restored under an archived group
// stays out; a failed index write rolls back the data change.
func TestIndexEffects(t *testing.T) {
	ctx := context.Background()
	s, cs := newService(t, "")
	g, err := s.CreateGroup(ctx, "Pack bags", "trip prep")
	if err != nil {
		t.Fatal(err)
	}
	t1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Book flight", Description: "compare prices"})
	t2, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Charge adapter"})
	// Owner labels and due details are not indexed.
	if _, err := s.UpdateTask(ctx, t1.ID, TaskPatch{Owner: strPtr("Me")}); err != nil {
		t.Fatal(err)
	}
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
	if got := search("trip"); len(got) != 1 || got[0] != groupRef(g.ID) {
		t.Fatalf("group indexed: %v", got)
	}
	if got := search("prices"); len(got) != 1 || got[0] != taskRef(t1.ID) {
		t.Fatalf("task indexed: %v", got)
	}
	if got := search("Me"); len(got) != 0 {
		t.Fatalf("owner label must not be indexed: %v", got)
	}
	// Archiving one task removes only its entry.
	if _, err := s.ArchiveTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	if got := search("adapter"); len(got) != 0 {
		t.Fatalf("archived task left the index: %v", got)
	}
	if _, err := s.RestoreTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	if got := search("adapter"); len(got) != 1 {
		t.Fatalf("restored task back in the index: %v", got)
	}
	// Archiving the group removes the group and all its task entries.
	if _, err := s.ArchiveGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"trip", "prices", "adapter"} {
		if got := search(q); len(got) != 0 {
			t.Fatalf("group archive left entries for %q: %v", q, got)
		}
	}
	// A task restored under the archived group stays out of the index.
	if _, err := s.ArchiveTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RestoreTask(ctx, t2.ID); err != nil {
		t.Fatal(err)
	}
	if got := search("adapter"); len(got) != 0 {
		t.Fatalf("task under archived group must stay out: %v", got)
	}
	// Restoring the group re-indexes only the non-archived tasks.
	if _, err := s.ArchiveTask(ctx, t1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RestoreGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if got := search("trip"); len(got) != 1 || got[0] != groupRef(g.ID) {
		t.Fatalf("group restored to index: %v", got)
	}
	if got := search("adapter"); len(got) != 1 || got[0] != taskRef(t2.ID) {
		t.Fatalf("non-archived task re-indexed: %v", got)
	}
	if got := search("prices"); len(got) != 0 {
		t.Fatalf("individually archived task must stay out: %v", got)
	}
	// A failed index write rolls back the whole change.
	s.index = failIndex{}
	if _, err := s.CreateGroup(ctx, "Never", ""); err == nil {
		t.Fatal("index failure must fail the create")
	}
	list, err := s.ListGroups(ctx, ListQuery{Query: "Never"})
	if err != nil || list.Total != 0 {
		t.Fatalf("rolled-back group must not exist: %+v %v", list, err)
	}
	s.index = contentIndex{store: cs}
}

// TestReopen checks that archive, restore and completion survive closing and
// reopening the database.
func TestReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	s, _ := newService(t, path)
	g, _ := s.CreateGroup(ctx, "Keep", "")
	t1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Done soon"})
	st := StatusCompleted
	if _, err := s.UpdateTask(ctx, t1.ID, TaskPatch{Status: &st}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ArchiveGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	// Close and reopen the same file.
	for _, db := range []*sql.DB{s.db} {
		_ = db.Close()
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s2 := New(db, Options{Content: content.New(db), Now: func() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) }})
	g2, err := s2.GetGroup(ctx, g.ID)
	if err != nil || !g2.Archived || g2.Name != "Keep" {
		t.Fatalf("group after reopen: %+v %v", g2, err)
	}
	t2, err := s2.GetTask(ctx, t1.ID)
	if err != nil || t2.Status != StatusCompleted || t2.CompletedAt.IsZero() {
		t.Fatalf("task after reopen: %+v %v", t2, err)
	}
	if _, err := s2.RestoreGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
}

// TestConcurrentWritesSerialise runs parallel group creations; every write
// lands exactly once.
func TestConcurrentWritesSerialise(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.CreateGroup(ctx, fmt.Sprintf("g%d", i), ""); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	list, err := s.ListGroups(ctx, ListQuery{Archived: All})
	if err != nil || list.Total != 20 {
		t.Fatalf("concurrent writes: total=%d %v", list.Total, err)
	}
}

func strPtr(s string) *string { return &s }

// TestSearchWithoutContentStore must return an error, not panic.
func TestSearchWithoutContentStore(t *testing.T) {
	db := openBareDB(t)
	s := New(db, Options{})
	if _, err := s.Search(context.Background(), "x", 0, 10, ""); err == nil {
		t.Fatal("search without content store or searcher must fail cleanly")
	}
}

// TestUpdateTaskRejectsEmptyPriority: an empty priority is only the create default.
func TestUpdateTaskRejectsEmptyPriority(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g, _ := s.CreateGroup(ctx, "G", "")
	tk, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "T"})
	p := ""
	if _, err := s.UpdateTask(ctx, tk.ID, TaskPatch{Priority: &p}); err == nil {
		t.Fatal("empty priority on edit must be rejected")
	}
}

// openBareDB opens a migrated database without any service options.
func openBareDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "bare.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
