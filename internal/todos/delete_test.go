// Tests for permanent deletion: a deleted task or group is gone with its
// prerequisites and search index entries, and deleting what does not exist
// fails cleanly.
package todos

import (
	"context"
	"errors"
	"testing"

	"falco/internal/content"
)

// indexRefs returns the refs of everything the content store finds for q.
func indexRefs(t *testing.T, ctx context.Context, cs *content.Store, q string) []string {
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

// TestDeleteTask checks that deleting a task removes the row, its
// prerequisite links in both directions and its index entry, and that a
// second delete or an unknown id fails with ErrNotFound.
func TestDeleteTask(t *testing.T) {
	ctx := context.Background()
	s, cs := newService(t, "")
	g, err := s.CreateGroup(ctx, "Pack bags", "trip prep")
	if err != nil {
		t.Fatal(err)
	}
	t1, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Book flight", Description: "compare prices"})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Charge adapter", Prereqs: []string{t1.ID}})
	if err != nil {
		t.Fatal(err)
	}
	t3, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Print boarding pass", Prereqs: []string{t1.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := indexRefs(t, ctx, cs, "prices"); len(got) != 1 {
		t.Fatalf("task indexed before delete: %v", got)
	}
	if err := s.DeleteTask(ctx, t1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetTask(ctx, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted task still readable: %v", err)
	}
	// The prerequisite links are gone in both directions.
	for _, tsk := range []Task{t2, t3} {
		got, err := s.GetTask(ctx, tsk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Prereqs) != 0 {
			t.Fatalf("task %s kept prerequisites of the deleted task: %v", tsk.ID, got.Prereqs)
		}
	}
	if got := indexRefs(t, ctx, cs, "prices"); len(got) != 0 {
		t.Fatalf("deleted task left its index entry: %v", got)
	}
	// The group and the other tasks are untouched.
	if _, err := s.GetGroup(ctx, g.ID); err != nil {
		t.Fatalf("group gone with one task: %v", err)
	}
	if err := s.DeleteTask(ctx, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if err := s.DeleteTask(ctx, "ffffffffffffffffffffffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if err := s.DeleteTask(ctx, "short"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
}

// TestDeleteGroup checks that deleting a group removes it with all its tasks,
// their prerequisite links and index entries, frees a slot under the
// active-group cap, and fails cleanly for unknown ids.
func TestDeleteGroup(t *testing.T) {
	ctx := context.Background()
	s, cs := newService(t, "")
	g, err := s.CreateGroup(ctx, "Pack bags", "trip prep")
	if err != nil {
		t.Fatal(err)
	}
	t1, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Book flight", Description: "compare prices"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Charge adapter", Prereqs: []string{t1.ID}}); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateGroup(ctx, "Errands", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetGroup(ctx, g.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted group still readable: %v", err)
	}
	if _, err := s.GetTask(ctx, t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("task of deleted group still readable: %v", err)
	}
	for _, q := range []string{"trip", "prices", "adapter"} {
		if got := indexRefs(t, ctx, cs, q); len(got) != 0 {
			t.Fatalf("deleted group left index entries for %q: %v", q, got)
		}
	}
	// The other group is untouched and the list shrinks by one.
	if _, err := s.GetGroup(ctx, other.ID); err != nil {
		t.Fatalf("other group gone: %v", err)
	}
	list, err := s.ListGroups(ctx, ListQuery{})
	if err != nil || list.Total != 1 {
		t.Fatalf("list after delete: %+v %v", list, err)
	}
	if err := s.DeleteGroup(ctx, g.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if err := s.DeleteGroup(ctx, "ffffffffffffffffffffffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

// TestDeleteGroupFreesCap checks that deleting an active group makes room
// under the active-group cap again, so deletion is a real way out and not
// just archive with extra steps.
func TestDeleteGroupFreesCap(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	// Fill every active slot, then confirm the cap refuses one more.
	var ids []string
	for i := 0; i < s.maxActiveGroups; i++ {
		g, err := s.CreateGroup(ctx, "Group "+string(rune('a'+i)), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, g.ID)
	}
	if _, err := s.CreateGroup(ctx, "One too many", ""); !errors.Is(err, ErrTooMany) {
		t.Fatalf("cap not enforced: %v", err)
	}
	if err := s.DeleteGroup(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, "Room again", ""); err != nil {
		t.Fatalf("deleted group did not free a slot: %v", err)
	}
}
