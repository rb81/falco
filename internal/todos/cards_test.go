// Tests for the two To-dos chat cards: templates pass the generic lint, the
// data is bounded, truncation is marked, statuses are labelled with words, and
// a missing cards service fails the card without breaking list or edit.
package todos

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/cards"
	"falco/internal/content"
	"falco/internal/storage"
)

// newCardService opens a fresh database with content, cards and a fixed clock.
func newCardService(t *testing.T) (*Service, *cards.Service) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cs := cards.NewService(db, nil, nil, nil)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := New(db, Options{Content: content.New(db), Cards: cs, Now: func() time.Time { return now }})
	return s, cs
}

// render fills a stored card's template with its data, the way the frame does.
func render(t *testing.T, cs *cards.Service, card cards.Card) string {
	t.Helper()
	data, err := cards.ParseData(card.Data)
	if err != nil {
		t.Fatal(err)
	}
	out, err := cards.Render(card.HTML, data)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCardTemplatesLint checks both fixed templates pass the generic checks.
func TestCardTemplatesLint(t *testing.T) {
	for _, src := range []string{groupListTemplate, taskTemplate} {
		if _, err := cards.Lint(src); err != nil {
			t.Fatalf("template failed lint: %v", err)
		}
	}
}

// TestGroupCard checks the group task-list card: snapshot content, status
// words, due text, prerequisite summary, the "N more" note and truncation.
func TestGroupCard(t *testing.T) {
	ctx := context.Background()
	s, cs := newCardService(t)
	g, err := s.CreateGroup(ctx, "Trip", "packing list")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	a, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Book flight", DueAt: due, DueZone: "Europe/Berlin"})
	b, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Charge adapter", Prereqs: []string{a.ID}})
	st := StatusCompleted
	if _, err := s.UpdateTask(ctx, b.ID, TaskPatch{Status: &st}); err != nil {
		t.Fatal(err)
	}
	// A third, overdue task to exercise the overdue label.
	past := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Visa", DueAt: past}); err != nil {
		t.Fatal(err)
	}
	// Nine more tasks to force the "N more" note beyond the 8-row cap.
	for i := 0; i < 9; i++ {
		if _, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Item"}); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := s.GroupCard(ctx, "conv1", g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(marker, "![Trip](card:") || !strings.HasSuffix(marker, ")") {
		t.Fatalf("marker: %q", marker)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(marker, "![Trip](card:"), ")")
	card, err := cs.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if card.Source != CardSource || card.Template != GroupCardTemplate || card.ConversationID != "conv1" {
		t.Fatalf("stored card: %+v", card)
	}
	if len(card.Data) > cards.MaxDataBytes {
		t.Fatalf("card data too large: %d", len(card.Data))
	}
	html := render(t, cs, card)
	for _, want := range []string{"Trip", "packing list", "Book flight", "Charge adapter", "Visa",
		"Open", "Completed", "Overdue", "2026-12-24 10:00 Europe/Berlin", "1 prerequisite", "4 more"} {
		if !strings.Contains(html, want) {
			t.Fatalf("card HTML missing %q:\n%s", want, html)
		}
	}
	// Only the first 8 rows render; the note counts the rest truthfully.
	if n := strings.Count(html, `class="title"`); n != 8 {
		t.Fatalf("expected the 8-row cap, got %d rows", n)
	}
	if strings.Count(html, "Item") != 5 {
		t.Fatalf("expected 5 of the generic items in the first 8 rows, got %d", strings.Count(html, "Item"))
	}
	// A long group name is truncated and marked.
	long, err := s.CreateGroup(ctx, strings.Repeat("n", maxCardNameRunes+10), "")
	if err != nil {
		t.Fatal(err)
	}
	marker, err = s.GroupCard(ctx, "conv1", long.ID)
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimSuffix(strings.TrimPrefix(marker, "!["), ")")
	id = id[strings.Index(id, "card:")+5:]
	card, err = cs.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if html := render(t, cs, card); !strings.Contains(html, "(truncated)") {
		t.Fatalf("truncation not marked:\n%s", html)
	}
}

// TestTaskCard checks the single-task card: group, owner, priority, status,
// due with zone, and prerequisite names capped at three plus a count.
func TestTaskCard(t *testing.T) {
	ctx := context.Background()
	s, cs := newCardService(t)
	g, _ := s.CreateGroup(ctx, "Work", "")
	due := time.Date(2026, 12, 25, 17, 30, 0, 0, time.UTC)
	var prereqIDs []string
	for i := 0; i < 5; i++ {
		p, err := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "Step " + string(rune('A'+i))})
		if err != nil {
			t.Fatal(err)
		}
		prereqIDs = append(prereqIDs, p.ID)
	}
	t1, err := s.CreateTask(ctx, TaskInput{
		GroupID: g.ID, Title: "Ship release", Description: "d", Owner: "Me",
		Priority: PriorityHigh, DueAt: due, DueZone: "Europe/Berlin", Prereqs: prereqIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	marker, err := s.TaskCard(ctx, "conv1", t1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(marker, "![Ship release](card:") {
		t.Fatalf("marker: %q", marker)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(marker, "![Ship release](card:"), ")")
	card, err := cs.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if card.Template != TaskCardTemplate || card.Source != CardSource {
		t.Fatalf("stored card: %+v", card)
	}
	html := render(t, cs, card)
	for _, want := range []string{"Ship release", "Work", "Open", "high", "Me",
		"2026-12-25 18:30 Europe/Berlin", "Step A", "Step B", "Step C", "and 2 more"} {
		if !strings.Contains(html, want) {
			t.Fatalf("card HTML missing %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, "Step D") {
		t.Fatalf("prerequisite names must be capped at three:\n%s", html)
	}
	// Unknown group/task ids fail without a marker.
	if _, err := s.TaskCard(ctx, "conv1", strings.Repeat("e", 32)); err == nil {
		t.Fatal("unknown task must fail")
	}
}

// TestCardFailureIsolated checks that without a cards service the card call
// fails cleanly while list and edit keep working.
func TestCardFailureIsolated(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t, "")
	g, _ := s.CreateGroup(ctx, "G", "")
	t1, _ := s.CreateTask(ctx, TaskInput{GroupID: g.ID, Title: "T"})
	if _, err := s.GroupCard(ctx, "conv1", g.ID); err == nil {
		t.Fatal("card without a cards service must fail")
	}
	if _, err := s.TaskCard(ctx, "conv1", t1.ID); err == nil {
		t.Fatal("card without a cards service must fail")
	}
	if _, err := s.ListGroups(ctx, ListQuery{}); err != nil {
		t.Fatalf("list must still work: %v", err)
	}
	title := "T2"
	if _, err := s.UpdateTask(ctx, t1.ID, TaskPatch{Title: &title}); err != nil {
		t.Fatalf("edit must still work: %v", err)
	}
}
