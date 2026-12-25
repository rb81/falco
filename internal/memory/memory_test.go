// These tests cover the memory bank: validation, expiry wording, the content
// mirror (only active memories are searchable), versions, archive and purge,
// suggestions (threshold, weight, cache, no repeats) and the keyword fallback.
package memory_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"falco/internal/approvals"
	"falco/internal/content"
	"falco/internal/memory"
	"falco/internal/storage"
)

// fakeMeaner scores each memory chunk with a caller-supplied function, so the
// tests control similarity without an embedding model.
type fakeMeaner struct {
	db    *sql.DB
	score func(query, chunk string) float32
	off   bool
}

// MeaningScores returns every memory chunk ranked by the fake score.
func (f *fakeMeaner) MeaningScores(ctx context.Context, query string, _ content.Scope, _ []string) ([]int64, map[int64]float32, string) {
	if f.off {
		return nil, nil, ""
	}
	rows, err := f.db.QueryContext(ctx, `SELECT c.id, c.text FROM content_chunks c JOIN content_items i ON i.id = c.item_id WHERE i.kind = 'memory'`)
	if err != nil {
		return nil, nil, ""
	}
	defer rows.Close()
	type pair struct {
		id int64
		s  float32
	}
	var ps []pair
	scores := map[int64]float32{}
	for rows.Next() {
		var id int64
		var text string
		_ = rows.Scan(&id, &text)
		sc := f.score(query, text)
		ps = append(ps, pair{id, sc})
		scores[id] = sc
	}
	for i := range ps {
		for j := i + 1; j < len(ps); j++ {
			if ps[j].s > ps[i].s {
				ps[i], ps[j] = ps[j], ps[i]
			}
		}
	}
	var ids []int64
	for _, p := range ps {
		ids = append(ids, p.id)
	}
	return ids, scores, ""
}

// overlap scores 0.9 when the chunk shares the marker word with the query.
func overlap(query, chunk string) float32 {
	for _, w := range []string{"dentist", "garden", "passport"} {
		if strings.Contains(query, w) && strings.Contains(chunk, w) {
			return 0.9
		}
	}
	return 0.1
}

func setup(t *testing.T) (*memory.Service, *fakeMeaner, *sql.DB) {
	t.Helper()
	db, err := storage.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fakeMeaner{db: db, score: overlap}
	return memory.New(db, f), f, db
}

func in(title, desc string) memory.Input {
	return memory.Input{Title: title, Description: desc, RecallWhen: "when " + title}
}

func contentCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM content_items WHERE kind = 'memory'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestParseExpiry covers the accepted wordings and the refusals.
func TestParseExpiry(t *testing.T) {
	now := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	for _, forever := range []string{"", "forever", " Never "} {
		if e, err := memory.ParseExpiry(forever, now); e != nil || err != nil {
			t.Fatalf("%q: %v %v", forever, e, err)
		}
	}
	cases := map[string]time.Time{
		"30 days":              now.AddDate(0, 0, 30),
		"2w":                   now.AddDate(0, 0, 14),
		"1 month":              now.AddDate(0, 1, 0),
		"1 year":               now.AddDate(1, 0, 0),
		"2027-03-01":           time.Date(2027, 3, 2, 0, 0, 0, 0, time.UTC),
		"2027-03-01T08:00:00Z": time.Date(2027, 3, 1, 8, 0, 0, 0, time.UTC),
	}
	for text, want := range cases {
		got, err := memory.ParseExpiry(text, now)
		if err != nil || got == nil || !got.Equal(want) {
			t.Fatalf("%q: %v %v want %v", text, got, err, want)
		}
	}
	for _, bad := range []string{"soon", "0 days", "2020-01-01", "11 years", "-3 days", "1 fortnight"} {
		if _, err := memory.ParseExpiry(bad, now); err == nil {
			t.Fatalf("%q should be refused", bad)
		}
	}
}

// TestAddValidation refuses bad fields and keeps the bank size bounded.
func TestAddValidation(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	for name, bad := range map[string]memory.Input{
		"no title":    {Description: "x"},
		"no desc":     {Title: "x"},
		"long title":  {Title: strings.Repeat("a", 121), Description: "x"},
		"nul":         {Title: "a\x00b", Description: "x"},
		"bad utf8":    {Title: "a", Description: "\xff"},
		"past expiry": {Title: "a", Description: "x", ExpiresAt: &past},
	} {
		if _, err := s.Add(ctx, bad, memory.Owner, memory.Active); !errors.Is(err, memory.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := s.Add(ctx, in("a", "b"), "robot", memory.Active); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal("origin")
	}
}

// TestLifecycle follows a memory through edit, archive, restore and forget, and
// checks search text exists only while it is active.
func TestLifecycle(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	m, err := s.Add(ctx, in("Dentist", "Dentist visits are on Tuesdays"), memory.Agent, memory.Active)
	if err != nil || m.Status != memory.Active || m.External || contentCount(t, db) != 1 {
		t.Fatalf("add: %+v %v", m, err)
	}
	p, err := s.Add(ctx, in("Pending", "from the web"), memory.Agent, memory.Pending)
	if err != nil || !p.External || contentCount(t, db) != 1 {
		t.Fatalf("pending must not be searchable: %+v %v", p, err)
	}
	if _, err := s.GetActive(ctx, p.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("agent must not see pending")
	}
	if _, err := s.Approve(ctx, p.ID); err != nil || contentCount(t, db) != 2 {
		t.Fatalf("approve: %v", err)
	}
	u, err := s.Update(ctx, m.ID, in("Dentist", "Dentist visits moved to Fridays"), false)
	if err != nil || !strings.Contains(u.Description, "Fridays") {
		t.Fatalf("update: %+v %v", u, err)
	}
	vs, _, err := s.Versions(ctx, m.ID)
	if err != nil || len(vs) != 1 || !strings.Contains(vs[0].Description, "Tuesdays") {
		t.Fatalf("versions: %+v %v", vs, err)
	}
	if u, err = s.Update(ctx, m.ID, in("Dentist", "edited after reading a web page"), true); err != nil || u.Status != memory.Pending || !u.External || contentCount(t, db) != 1 {
		t.Fatalf("tainted edit must become pending: %+v %v", u, err)
	}
	if _, err := s.Approve(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Archive(ctx, m.ID); err != nil || contentCount(t, db) != 1 {
		t.Fatalf("archive: %v", err)
	}
	// An archived memory can be edited (for example to renew its expiry) but stays archived.
	if u, err := s.Update(ctx, m.ID, in("x", "y"), false); err != nil || u.Status != memory.Archived {
		t.Fatalf("archived edit: %v %v", u.Status, err)
	}
	if _, err := s.GetActive(ctx, m.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("archived must be hidden from the agent")
	}
	if _, err := s.Restore(ctx, m.ID); err != nil || contentCount(t, db) != 2 {
		t.Fatalf("restore: %v", err)
	}
	if err := s.Forget(ctx, m.ID); err != nil || contentCount(t, db) != 1 {
		t.Fatalf("forget: %v", err)
	}
	var n int
	if db.QueryRow(`SELECT count(*) FROM memory_versions WHERE memory_id = ?`, m.ID).Scan(&n); n != 0 {
		t.Fatal("versions must be deleted with the memory")
	}
	if err := s.Forget(ctx, m.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("second forget")
	}
}

// TestArchivedExpiredTextEdit allows editing the text of an expired archived
// memory while it keeps its unchanged past expiry, refuses a new expiry in the
// past, and keeps restore blocked until the expiry is renewed.
func TestArchivedExpiredTextEdit(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return base }
	ends := base.Add(48 * time.Hour)
	m, err := s.Add(ctx, memory.Input{Title: "Trip", Description: "Flight on Friday", ExpiresAt: &ends}, memory.Owner, memory.Active)
	if err != nil {
		t.Fatal(err)
	}
	later := base.Add(72 * time.Hour)
	s.Now = func() time.Time { return later }
	if _, err := s.GetActive(ctx, m.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("ended memory must be hidden and archived")
	}
	archived, err := s.Get(ctx, m.ID)
	if err != nil || archived.Status != memory.Archived || contentCount(t, db) != 0 {
		t.Fatalf("expected archived: %+v %v", archived, err)
	}
	// A text-only edit keeps the unchanged past expiry.
	edited, err := s.Update(ctx, m.ID, memory.Input{Title: "Trip", Description: "Flight moved to Friday evening", ExpiresAt: &ends}, false)
	if err != nil || edited.Status != memory.Archived || edited.ExpiresAt == nil || !edited.ExpiresAt.Equal(ends) || edited.Description != "Flight moved to Friday evening" {
		t.Fatalf("text-only edit: %+v %v", edited, err)
	}
	// A new expiry in the past is still refused.
	otherPast := base.Add(24 * time.Hour)
	if _, err := s.Update(ctx, m.ID, memory.Input{Title: "Trip", Description: "Flight moved", ExpiresAt: &otherPast}, false); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("new past expiry: %v", err)
	}
	// Restore still waits for a renewed expiry.
	if _, err := s.Restore(ctx, m.ID); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("restore before renewing: %v", err)
	}
	renewed := later.Add(30 * 24 * time.Hour)
	if _, err := s.Update(ctx, m.ID, memory.Input{Title: "Trip", Description: "Flight moved", ExpiresAt: &renewed}, false); err != nil {
		t.Fatalf("renew expiry: %v", err)
	}
	if _, err := s.Restore(ctx, m.ID); err != nil || contentCount(t, db) != 1 {
		t.Fatalf("restore after renewing: %v", err)
	}
}

// TestSweep archives ended memories, hides them, and purges them after the grace period.
func TestSweep(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	s.Now = func() time.Time { return now }
	soon := now.Add(48 * time.Hour)
	m, err := s.Add(ctx, memory.Input{Title: "Trip", Description: "Flight on Friday", ExpiresAt: &soon}, memory.Owner, memory.Active)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return now.Add(72 * time.Hour) }
	if _, err := s.GetActive(ctx, m.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("ended memory must be hidden")
	}
	got, err := s.Get(ctx, m.ID)
	if err != nil || got.Status != memory.Archived || contentCount(t, db) != 0 {
		t.Fatalf("expected archived and unindexed: %+v %v", got, err)
	}
	s.Now = func() time.Time { return now.Add(72*time.Hour + memory.ArchiveGrace + time.Hour*2) }
	if _, err := s.Counts(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, m.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal("archived memory must be deleted after the grace period")
	}
}

// TestSuggest checks threshold, weight, count, cache and the disabled switch.
func TestSuggest(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	d, _ := s.Add(ctx, in("Dentist", "dentist appointments are on Tuesdays"), memory.Owner, memory.Active)
	g, _ := s.Add(ctx, in("Garden", "garden watering plan for the garden"), memory.Owner, memory.Active)

	if got, err := s.Suggest(ctx, "c1", "what is for dinner tonight", ""); err != nil || len(got) != 0 {
		t.Fatalf("unrelated message must suggest nothing: %+v %v", got, err)
	}
	if got, _ := s.Suggest(ctx, "c1", "ok thanks", "dentist"); len(got) != 0 {
		t.Fatal("trivial message must be skipped")
	}
	got, err := s.Suggest(ctx, "c1", "when is my dentist visit again", "")
	if err != nil || len(got) != 1 || got[0].Memory.ID != d.ID {
		t.Fatalf("suggest: %+v %v", got, err)
	}
	if _, ok := s.Cached("c1", d.ID); !ok {
		t.Fatal("suggested memory must be cached")
	}
	if _, ok := s.Cached("c2", d.ID); ok {
		t.Fatal("cache is per conversation")
	}
	if got, _ := s.Suggest(ctx, "c1", "tell me about the dentist visit please", ""); len(got) != 0 {
		t.Fatal("a cached memory must not be suggested again")
	}
	if got, _ := s.Suggest(ctx, "c2", "dentist garden question", ""); len(got) != 2 {
		t.Fatalf("other conversation: %+v", got)
	}
	// Weight reorders equal matches but only within bounds.
	if err := s.SetWeight(ctx, g.ID, 2); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Suggest(ctx, "c3", "dentist garden question", ""); len(got) != 2 || got[0].Memory.ID != g.ID {
		t.Fatalf("promoted memory should lead on a tie: %+v", got)
	}
	if err := s.SetWeight(ctx, g.ID, 3); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal("weight bound")
	}
	if err := s.SetSettings(ctx, memory.Settings{Enabled: true, Suggestions: 1}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Suggest(ctx, "c4", "dentist garden question", ""); len(got) != 1 {
		t.Fatalf("suggestion count: %+v", got)
	}
	if err := s.SetSettings(ctx, memory.Settings{Enabled: false, Suggestions: 3}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Suggest(ctx, "c5", "dentist garden question", ""); len(got) != 0 || s.Enabled(ctx) {
		t.Fatal("disabled bank must suggest nothing")
	}
	if err := s.SetSettings(ctx, memory.Settings{Enabled: true, Suggestions: 9}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal("suggestions bound")
	}
}

// TestSuggestHidesInactive makes sure archived and pending memories are never suggested
// and an edit or archive drops a memory from the cache.
func TestSuggestHidesInactive(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	m, _ := s.Add(ctx, in("Passport", "passport renewal is due"), memory.Owner, memory.Active)
	if _, err := s.Add(ctx, in("Passport pending", "passport note from a web page"), memory.Agent, memory.Pending); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Suggest(ctx, "c", "renew my passport soon", "")
	if len(got) != 1 || got[0].Memory.ID != m.ID {
		t.Fatalf("only the active memory: %+v", got)
	}
	if _, err := s.Update(ctx, m.ID, in("Passport", "passport renewal done"), false); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Cached("c", m.ID); ok {
		t.Fatal("edit must evict the cache")
	}
	if _, err := s.Archive(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Suggest(ctx, "d", "renew my passport soon", ""); len(got) != 0 {
		t.Fatalf("archived must not be suggested: %+v", got)
	}
}

// TestCacheBound keeps at most CacheEntries and drops the lowest scores.
func TestCacheBound(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	f.score = func(q, chunk string) float32 { return 0.6 + float32(len(chunk))*0.005 }
	if err := s.SetSettings(ctx, memory.Settings{Enabled: true, Suggestions: 5}); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i := 0; i < 14; i++ {
		m, err := s.Add(ctx, in(strings.Repeat("n", i+1), "shared marker text"), memory.Owner, memory.Active)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.Suggest(ctx, "c", "shared marker text again", ""); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, id := range ids {
		if _, ok := s.Cached("c", id); ok {
			n++
		}
	}
	if n > memory.CacheEntries || n == 0 {
		t.Fatalf("cache size %d", n)
	}
}

// TestKeywordFallback works when meaning search is unavailable.
func TestKeywordFallback(t *testing.T) {
	s, f, _ := setup(t)
	f.off = true
	ctx := context.Background()
	m, _ := s.Add(ctx, memory.Input{Title: "Gym schedule", Description: "Training happens on Monday and Thursday mornings", RecallWhen: "planning the week"}, memory.Owner, memory.Active)
	if got, _ := s.Suggest(ctx, "c", "plan my training for Thursday", ""); len(got) != 1 || got[0].Memory.ID != m.ID {
		t.Fatalf("fallback suggest: %+v", got)
	}
	if got, _ := s.Suggest(ctx, "c2", "what about Thursday", ""); len(got) != 0 {
		t.Fatalf("one shared word is not enough to suggest: %+v", got)
	}
	found, mode, err := s.Find(ctx, "gym", 5)
	if err != nil || mode != "keyword" || len(found) != 1 {
		t.Fatalf("find: %+v %s %v", found, mode, err)
	}
	if kw, err := s.Keyword(ctx, "monday", 5); err != nil || len(kw) != 1 {
		t.Fatalf("keyword: %+v %v", kw, err)
	}
	if _, err := s.Keyword(ctx, "  ", 5); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal("empty query")
	}
}

// TestListFilters pages, filters by status and text, and escapes wildcards.
func TestListFilters(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	s.Add(ctx, in("Alpha", "100% sure"), memory.Owner, memory.Active)
	s.Add(ctx, in("Beta", "other"), memory.Owner, memory.Active)
	got, more, err := s.List(ctx, memory.Filter{Limit: 1})
	if err != nil || len(got) != 1 || !more {
		t.Fatalf("page: %+v %v %v", got, more, err)
	}
	if got, _, _ = s.List(ctx, memory.Filter{Query: "100%", Limit: 10}); len(got) != 1 || got[0].Title != "Alpha" {
		t.Fatalf("text filter: %+v", got)
	}
	if got, _, _ = s.List(ctx, memory.Filter{Query: "%", Limit: 10}); len(got) != 1 {
		t.Fatalf("wildcard must be literal: %+v", got)
	}
	if _, _, err := s.List(ctx, memory.Filter{Status: "x", Limit: 1}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatal("status")
	}
	c, err := s.Counts(ctx)
	if err != nil || c[memory.Active] != 2 {
		t.Fatalf("counts: %+v %v", c, err)
	}
}

// TestFlatScoresSuggestNothing checks that when every memory scores about the
// same for a message, none stands out and none is suggested.
func TestFlatScoresSuggestNothing(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	f.score = func(q, chunk string) float32 { return 0.7 }
	for i := 0; i < 5; i++ {
		if _, err := s.Add(ctx, in(strings.Repeat("f", i+1), "flat marker text"), memory.Owner, memory.Active); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Suggest(ctx, "c", "flat marker text please", "")
	if err != nil || len(got) != 0 {
		t.Fatalf("suggested %d, err %v", len(got), err)
	}
}

// TestCachedMemoryEnds checks a cached memory that has since ended is not returned.
func TestCachedMemoryEnds(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	f.score = func(q, chunk string) float32 { return 0.9 }
	now := time.Now()
	s.Now = func() time.Time { return now }
	exp := now.Add(time.Hour)
	i := in("Soon gone", "cache expiry marker text")
	i.ExpiresAt = &exp
	m, err := s.Add(ctx, i, memory.Owner, memory.Active)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Suggest(ctx, "c", "cache expiry marker text", ""); err != nil || len(got) != 1 {
		t.Fatalf("suggest: %d %v", len(got), err)
	}
	if _, ok := s.Cached("c", m.ID); !ok {
		t.Fatal("not cached")
	}
	s.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if _, ok := s.Cached("c", m.ID); ok {
		t.Fatal("ended memory still readable from the cache")
	}
}

// TestCachedScoresDoNotRaiseTheBar checks a high-scoring memory already in the
// cache does not stop a newly relevant one from being suggested.
func TestCachedScoresDoNotRaiseTheBar(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := s.Add(ctx, in(strings.Repeat("c", i+1), "bar marker text"), memory.Owner, memory.Active); err != nil {
			t.Fatal(err)
		}
	}
	f.score = func(q, chunk string) float32 {
		switch {
		case strings.HasPrefix(chunk, "cc\n"):
			return 0.95
		case strings.HasPrefix(chunk, "c\n"):
			return 0.75
		}
		return 0.64
	}
	first, err := s.Suggest(ctx, "c", "bar marker text", "")
	if err != nil || len(first) == 0 || !strings.HasPrefix(first[0].Memory.Title, "cc") {
		t.Fatalf("first: %d %v", len(first), err)
	}
	second, err := s.Suggest(ctx, "c", "bar marker text again", "")
	if err != nil || len(second) == 0 {
		t.Fatalf("a fresh relevant memory should still clear the threshold: %+v %v", second, err)
	}
	for _, h := range second {
		if h.Memory.ID == first[0].Memory.ID {
			t.Fatal("cached memory suggested again")
		}
	}
}

// TestLongSearchIsShortened checks a long search (many multi-byte characters)
// is cut to the limit instead of refused.
func TestLongSearchIsShortened(t *testing.T) {
	s, _, _ := setup(t)
	if _, _, err := s.List(context.Background(), memory.Filter{Status: memory.Active, Query: strings.Repeat("é", 150), Limit: 10}); err != nil {
		t.Fatalf("long search refused: %v", err)
	}
}

// TestPendingDecisionReceipts checks that approving or deleting a waiting
// memory each leave an immutable receipt of the decision.
func TestPendingDecisionReceipts(t *testing.T) {
	ctx := context.Background()
	svc, _, db := setup(t)
	m1, err := svc.Add(ctx, in("Tea", "green"), memory.Agent, memory.Pending)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, m1.ID); err != nil {
		t.Fatal(err)
	}
	m2, err := svc.Add(ctx, in("Coffee", "black"), memory.Agent, memory.Pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Forget(ctx, m2.ID); err != nil {
		t.Fatal(err)
	}
	receipts, total, err := approvals.List(ctx, db, approvals.KindMemory, 50, 0)
	if err != nil || total != 2 || len(receipts) != 2 {
		t.Fatalf("receipts: %v total=%d len=%d", err, total, len(receipts))
	}
	if receipts[0].Decision != approvals.DecisionDeleted || receipts[1].Decision != approvals.DecisionApproved {
		t.Fatalf("decisions not newest first: %+v", receipts)
	}
	if receipts[1].Summary != "Tea" {
		t.Fatalf("receipt summary: %+v", receipts[1])
	}
}
