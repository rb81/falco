// Tests for the usage chart window: which days Daily returns for new,
// long-running and lapsed installations.
package usage

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// dailyStore opens an in-memory ledger for a Daily test.
func dailyStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	s, err := New(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

// seedDay records calls on one UTC day, at midday so the day bucket is clear.
func seedDay(t *testing.T, db *sql.DB, day string, calls int) {
	t.Helper()
	for i := 0; i < calls; i++ {
		if _, err := db.Exec(`INSERT INTO model_usage(conversation_id, model, input_tokens, output_tokens, created_at)
			VALUES ('c', 'm', 10, 5, ?)`, day+"T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
}

// seedSpan records one call on every day from first to last inclusive.
func seedSpan(t *testing.T, db *sql.DB, first, last string) {
	t.Helper()
	for d := first; d <= last; d = addDays(d, 1) {
		seedDay(t, db, d, 1)
	}
}

// TestDailyEmpty checks that no use at all gives an empty window, not an
// error and not a nil list.
func TestDailyEmpty(t *testing.T) {
	s, _ := dailyStore(t)
	w, err := s.Daily(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "" || w.End != "" || w.Days == nil || len(w.Days) != 0 {
		t.Fatalf("empty window = %+v", w)
	}
}

// TestDailyNewInstallation checks that a few days of use show exactly those
// days: the window starts at the first day recorded and ends at the newest.
func TestDailyNewInstallation(t *testing.T) {
	s, db := dailyStore(t)
	seedDay(t, db, "2026-01-25", 2)
	seedDay(t, db, "2026-01-28", 1)
	seedDay(t, db, "2026-01-30", 3)
	w, err := s.Daily(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "2026-01-25" || w.End != "2026-01-30" {
		t.Fatalf("window = %s..%s", w.Start, w.End)
	}
	if len(w.Days) != 3 || w.Days[0].Day != "2026-01-25" || w.Days[2].Day != "2026-01-30" {
		t.Fatalf("days = %+v", w.Days)
	}
	// Calls on one day add up, and the list is oldest first.
	if w.Days[0].Calls != 2 || w.Days[0].Input != 20 || w.Days[0].Output != 10 {
		t.Fatalf("first day = %+v", w.Days[0])
	}
	if w.Days[1].Day != "2026-01-28" {
		t.Fatalf("middle day = %+v", w.Days[1])
	}
}

// TestDailyLapsed checks that an installation not used for weeks still shows
// its history: the window ends at the newest day with use, however long ago
// that was.
func TestDailyLapsed(t *testing.T) {
	s, db := dailyStore(t)
	seedDay(t, db, "2025-11-01", 1)
	seedDay(t, db, "2025-11-05", 1)
	seedDay(t, db, "2025-11-10", 1)
	w, err := s.Daily(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "2025-11-01" || w.End != "2025-11-10" || len(w.Days) != 3 {
		t.Fatalf("window = %+v", w)
	}
}

// TestDailyCapsLongHistory checks that a long history is capped at the most
// recent days of the window, counted back from the newest day with use.
func TestDailyCapsLongHistory(t *testing.T) {
	s, db := dailyStore(t)
	seedSpan(t, db, "2025-12-01", "2026-01-30") // 61 consecutive days
	w, err := s.Daily(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "2026-01-01" || w.End != "2026-01-30" {
		t.Fatalf("window = %s..%s", w.Start, w.End)
	}
	if len(w.Days) != 30 || w.Days[0].Day != "2026-01-01" || w.Days[29].Day != "2026-01-30" {
		t.Fatalf("days = %d, first %+v", len(w.Days), w.Days[0])
	}
}

// TestDailySparseHistory checks a history with more active days than the cap
// spread over a longer span: the window is still capped at 30 days and only
// the active days inside it are listed.
func TestDailySparseHistory(t *testing.T) {
	s, db := dailyStore(t)
	// One call every third day for a year: 122 active days over 365 days.
	for d := "2025-01-01"; d <= "2025-12-31"; d = addDays(d, 3) {
		seedDay(t, db, d, 1)
	}
	w, err := s.Daily(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if w.End != "2025-12-30" {
		t.Fatalf("end = %s", w.End)
	}
	if w.Start != addDays(w.End, -29) {
		t.Fatalf("start = %s, end = %s", w.Start, w.End)
	}
	for _, d := range w.Days {
		if d.Day < w.Start || d.Day > w.End {
			t.Fatalf("day %s outside window %s..%s", d.Day, w.Start, w.End)
		}
	}
	if len(w.Days) < 9 || len(w.Days) > 11 {
		t.Fatalf("sparse window should hold about ten active days, got %d", len(w.Days))
	}
}

// TestDailyCustomCap checks the cap argument and its default.
func TestDailyCustomCap(t *testing.T) {
	s, db := dailyStore(t)
	seedSpan(t, db, "2026-01-01", "2026-01-10")
	w, err := s.Daily(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "2026-01-06" || w.End != "2026-01-10" || len(w.Days) != 5 {
		t.Fatalf("cap 5: window = %+v", w)
	}
	// days <= 0 means 30: the whole ten-day history fits.
	w, err = s.Daily(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if w.Start != "2026-01-01" || len(w.Days) != 10 {
		t.Fatalf("default cap: window = %+v", w)
	}
}

// TestAddDays checks the day arithmetic, including month and year edges.
func TestAddDays(t *testing.T) {
	for _, c := range []struct {
		day  string
		n    int
		want string
	}{
		{"2026-01-30", -29, "2026-01-01"},
		{"2026-03-01", -1, "2026-02-28"},
		{"2024-03-01", -1, "2024-02-29"},
		{"2025-12-31", 1, "2026-01-01"},
		{"nonsense", 1, "nonsense"},
	} {
		if got := addDays(c.day, c.n); got != c.want {
			t.Errorf("addDays(%s, %d) = %s, want %s", c.day, c.n, got, c.want)
		}
	}
	// A seeded span walks day by day without skipping or repeating.
	seen := map[string]bool{}
	for d := "2026-02-25"; d <= "2026-03-05"; d = addDays(d, 1) {
		if seen[d] {
			t.Fatalf("addDays repeated %s", d)
		}
		seen[d] = true
	}
	if len(seen) != 9 {
		t.Fatalf("span walked %d days: %v", len(seen), seen)
	}
}
