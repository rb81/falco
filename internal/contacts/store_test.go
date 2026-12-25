// Tests for the contact book: people and details, the "me" mark, search and
// the change queue an agent uses to ask for edits and deletes.
package contacts

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/approvals"
	"falco/internal/storage"
)

// newStore opens a fresh database with the current schema.
func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return New(db)
}

func str(s string) *string { return &s }

// TestTouchCreatesPendingAndTracksPlugins checks the default status, the
// plugin sources and that an existing status is never changed.
func TestTouchCreatesPendingAndTracksPlugins(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	d, created, err := s.Touch(ctx, "a", "i1", "email", "x@example.com", "Xavier", SourceInbound)
	if err != nil || !created || d.Status != Pending {
		t.Fatalf("touch: %+v %v %v", d, created, err)
	}
	if err := s.SetDetail(ctx, d.ID, Approved, true); err != nil {
		t.Fatal(err)
	}
	d, created, err = s.Touch(ctx, "b", "i2", "email", "x@example.com", "Other", SourceOutbound)
	if err != nil || created || d.Status != Approved || len(d.PluginIDs) != 2 {
		t.Fatalf("second touch: %+v %v %v", d, created, err)
	}
	if p, _ := s.GetPerson(ctx, d.PersonID); p.Name != "Xavier" {
		t.Fatalf("name changed: %q", p.Name)
	}
	if list, _ := s.ListDetails(ctx, "b", "", 10); len(list) != 1 {
		t.Fatalf("plugin filter: %d", len(list))
	}
	if list, _ := s.ListDetails(ctx, "c", "", 10); len(list) != 0 {
		t.Fatalf("plugin filter leaked: %d", len(list))
	}
	if err := s.SetDetail(ctx, d.ID, Blocked, true); err != nil {
		t.Fatal(err)
	}
	if d, _ = s.GetDetail(ctx, d.ID); d.IsApprover {
		t.Fatal("a blocked detail kept its approver flag")
	}
}

// TestPeopleAndDetails covers grouping, conflicts, limits and search.
func TestPeopleAndDetails(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	p, err := s.CreatePerson(ctx, PersonInput{Name: "Ann", Group: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDetail(ctx, p.ID, DetailInput{Type: "email", Identifier: "ann@work.example", Label: "work", Source: SourceUser}); err != nil {
		t.Fatal(err)
	}
	d, err := s.AddDetail(ctx, p.ID, DetailInput{Type: "email", Identifier: "ann@home.example", Label: "personal", Source: SourceAgent})
	if err != nil || d.Status != Pending {
		t.Fatalf("agent detail: %+v %v", d, err)
	}
	if _, err := s.AddDetail(ctx, p.ID, DetailInput{Type: "email", Identifier: "ann@home.example", Source: SourceUser}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate address: %v", err)
	}
	if _, err := s.CreatePerson(ctx, PersonInput{Name: "bad\x01name"}); err != nil {
		t.Fatalf("control characters are cleaned from names: %v", err)
	}
	if _, err := s.CreatePerson(ctx, PersonInput{Name: "x", Notes: "bad\x01"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("control characters in notes: %v", err)
	}
	if got, _ := s.ListPeople(ctx, Filter{Query: "HOME"}); len(got) != 1 || len(got[0].Details) != 2 {
		t.Fatalf("search by address: %+v", got)
	}
	if got, _ := s.ListPeople(ctx, Filter{Status: Approved}); len(got) != 1 || len(got[0].Details) != 1 {
		t.Fatalf("approved only: %+v", got)
	}
	if got, _ := s.ListPeople(ctx, Filter{Query: "100%"}); len(got) != 0 {
		t.Fatalf("wildcards must be literal: %+v", got)
	}
	if g, _ := s.Groups(ctx); len(g) != 1 || g[0] != "work" {
		t.Fatalf("groups: %v", g)
	}
	if err := s.DeletePerson(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDetail(ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("details must go with the person: %v", err)
	}
}

// TestSetMeMovesTheMark checks that exactly one person is "me".
func TestSetMeMovesTheMark(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if _, err := s.Me(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no one is me yet: %v", err)
	}
	a, _ := s.CreatePerson(ctx, PersonInput{Name: "A"})
	b, _ := s.CreatePerson(ctx, PersonInput{Name: "B"})
	_ = s.SetMe(ctx, a.ID, true)
	_ = s.SetMe(ctx, b.ID, true)
	if me, _ := s.Me(ctx); me.ID != b.ID {
		t.Fatalf("me: %+v", me)
	}
	if got, _ := s.ListPeople(ctx, Filter{}); got[0].ID != b.ID {
		t.Fatal("me should be listed first")
	}
}

// TestChangesNeedApproval checks that proposals change nothing until approved
// and that the protections hold.
func TestChangesNeedApproval(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	p, _ := s.CreatePerson(ctx, PersonInput{Name: "Ann"})
	d, _ := s.AddDetail(ctx, p.ID, DetailInput{Type: "email", Identifier: "ann@example.com", Source: SourceUser})
	c, err := s.Propose(ctx, ChangeInput{Action: ActionEdit, PersonID: p.ID, Edits: Edits{Name: str("Anne")}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetPerson(ctx, p.ID); got.Name != "Ann" {
		t.Fatal("a proposal changed the contact")
	}
	if err := s.Approve(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetPerson(ctx, p.ID); got.Name != "Anne" {
		t.Fatalf("approved edit not applied: %q", got.Name)
	}
	if err := s.Approve(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a change can be decided once: %v", err)
	}
	// Label edits and detail deletes need a detail of that person.
	if _, err := s.Propose(ctx, ChangeInput{Action: ActionEdit, PersonID: p.ID, Edits: Edits{Label: str("x")}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("label without detail: %v", err)
	}
	if _, err := s.Propose(ctx, ChangeInput{Action: ActionEdit, PersonID: p.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty edit: %v", err)
	}
	c, _ = s.Propose(ctx, ChangeInput{Action: ActionDelete, PersonID: p.ID, DetailID: d.ID})
	if err := s.Reject(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDetail(ctx, d.ID); err != nil {
		t.Fatal("a rejected delete removed the detail")
	}
	// The user's own entry is protected, and a vanished target is rejected.
	_ = s.SetMe(ctx, p.ID, true)
	if _, err := s.Propose(ctx, ChangeInput{Action: ActionDelete, PersonID: p.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delete me: %v", err)
	}
	q, _ := s.CreatePerson(ctx, PersonInput{Name: "Bob"})
	c, _ = s.Propose(ctx, ChangeInput{Action: ActionDelete, PersonID: q.ID})
	_ = s.DeletePerson(ctx, q.ID)
	if err := s.Approve(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve gone target: %v", err)
	}
	if got, _ := s.GetChange(ctx, c.ID); got.Status != ChangeRejected {
		t.Fatalf("status: %s", got.Status)
	}
	if n, _ := s.CountPendingChanges(ctx); n != 0 {
		t.Fatalf("pending: %d", n)
	}
}

// TestOnApprovedFires checks listeners hear about approvals made through any
// Store on the same database, and only about approvals.
func TestOnApprovedFires(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	got := make(chan string, 4)
	s.OnApproved(func(typ, ident string) { got <- typ + ":" + ident })
	other := New(s.db)
	d, _, err := other.Touch(ctx, "a", "i1", "email", "x@example.com", "", SourceOutbound)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SetDetail(ctx, d.ID, Blocked, false); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-got:
		t.Fatalf("blocking notified %q", v)
	case <-time.After(50 * time.Millisecond):
	}
	if err := other.SetDetail(ctx, d.ID, Approved, false); err != nil {
		t.Fatal(err)
	}
	if v := <-got; v != "email:x@example.com" {
		t.Fatalf("notified %q", v)
	}
	p, _ := s.GetPerson(ctx, d.PersonID)
	if _, err := s.AddDetail(ctx, p.ID, DetailInput{Type: "email", Identifier: "y@example.com", Source: SourceUser}); err != nil {
		t.Fatal(err)
	}
	if v := <-got; v != "email:y@example.com" {
		t.Fatalf("notified %q", v)
	}
}

// TestChangeDecisionReceipts checks that approving and rejecting a proposal
// each leave an immutable receipt of the decision.
func TestChangeDecisionReceipts(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	p, _ := s.CreatePerson(ctx, PersonInput{Name: "Ann"})
	c1, err := s.Propose(ctx, ChangeInput{Action: ActionEdit, PersonID: p.ID, Edits: Edits{Name: str("Anne")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, c1.ID); err != nil {
		t.Fatal(err)
	}
	c2, err := s.Propose(ctx, ChangeInput{Action: ActionEdit, PersonID: p.ID, Edits: Edits{Name: str("Annie")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, c2.ID); err != nil {
		t.Fatal(err)
	}
	receipts, total, err := approvals.List(ctx, s.db, approvals.KindContact, 50, 0)
	if err != nil || total != 2 || len(receipts) != 2 {
		t.Fatalf("receipts: %v total=%d len=%d", err, total, len(receipts))
	}
	if receipts[0].Decision != approvals.DecisionRejected || receipts[1].Decision != approvals.DecisionApproved {
		t.Fatalf("decisions not newest first: %+v", receipts)
	}
	if receipts[1].Summary == "" || receipts[1].RequestedBy != "agent" || receipts[1].Source == "" {
		t.Fatalf("receipt fields incomplete: %+v", receipts[1])
	}
}
