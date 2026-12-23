// These tests cover the write-time contract directly: local times are
// resolved against the timezone parameter into an explicit offset, bare local
// times are refused, and the stored-instant check compares moments, not text.
// They also cover the id check: server paths are refused when a segment is a
// dot segment, also in its percent-encoded form.
package calendar

import (
	"strings"
	"testing"
)

// TestValidHref checks the id rules directly: plain server paths and paths
// with harmless percent-escapes pass, dot segments pass in no form.
func TestValidHref(t *testing.T) {
	valid := []string{
		"/cal/work/",
		"/cal/work/event.ics",
		"/zoho/cal-1/events/evt-9%40zoho.com",
		"/cal/work/100%25.ics",
	}
	for _, s := range valid {
		if !validHref(s) {
			t.Errorf("validHref(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"", "cal/work", "http://evil.example/a.ics", "/cal/work/a b.ics",
		"/cal/../x", "/cal/./x", "/cal/work/..",
		"/cal/%2e%2e/other", "/cal/%2E%2E/other", "/cal/%2e/other", "/cal/.%2e/other",
		"/cal/a%2f..%2fb", "/cal/a%5c..%5cb", "/cal/%zz",
	}
	for _, s := range invalid {
		if validHref(s) {
			t.Errorf("validHref(%q) = true, want false", s)
		}
	}
}

func TestNormalizeWriteTimes(t *testing.T) {
	// Local times plus a zone keep their wall clock and gain its offset.
	s, e, err := normalizeWriteTimes("2026-12-22T10:00:00", "2026-12-22T10:15:00", "Asia/Dubai")
	if err != nil || s != "2026-12-22T10:00:00+04:00" || e != "2026-12-22T10:15:00+04:00" {
		t.Fatalf("dubai: %q %q %v", s, e, err)
	}
	// The offset follows the zone's rule at that date (DST included).
	s, _, err = normalizeWriteTimes("2026-07-01T10:00:00", "2026-07-01T11:00:00", "Europe/London")
	if err != nil || s != "2026-07-01T10:00:00+01:00" {
		t.Fatalf("london summer: %q %v", s, err)
	}
	s, _, err = normalizeWriteTimes("2026-12-01T10:00:00", "2026-12-01T11:00:00", "Europe/London")
	if err != nil || s != "2026-12-01T10:00:00Z" {
		t.Fatalf("london winter: %q %v", s, err)
	}
	// Offset-qualified and date-only values pass through unchanged.
	s, e, err = normalizeWriteTimes("2026-12-22T10:00:00+04:00", "2026-12-22T10:15:00+04:00", "")
	if err != nil || s != "2026-12-22T10:00:00+04:00" || e != "2026-12-22T10:15:00+04:00" {
		t.Fatalf("offset: %q %q %v", s, e, err)
	}
	s, e, err = normalizeWriteTimes("2026-12-24", "2026-12-25", "")
	if err != nil || s != "2026-12-24" || e != "2026-12-25" {
		t.Fatalf("all-day: %q %q %v", s, e, err)
	}
}

func TestNormalizeWriteTimesRefusals(t *testing.T) {
	cases := []struct{ name, start, end, tz, want string }{
		{"bare local", "2026-12-22T10:00:00", "2026-12-22T10:15:00", "", "never guesses"},
		{"offset with zone", "2026-12-22T10:00:00Z", "2026-12-22T10:15:00Z", "Asia/Dubai", "timezone only applies"},
		{"all-day with zone", "2026-12-24", "2026-12-25", "Asia/Dubai", "timezone only applies"},
		{"unknown zone", "2026-12-22T10:00:00", "2026-12-22T10:15:00", "Mars/Olympus", "not a known time zone"},
		{"bad zone shape", "2026-12-22T10:00:00", "2026-12-22T10:15:00", "not a zone", "not a valid zone name"},
		{"end before start", "2026-12-22T10:00:00", "2026-12-22T09:00:00", "Asia/Dubai", "end is before start"},
		{"mixed kinds", "2026-12-24", "2026-12-25T10:00:00Z", "", "both be dates or both be times"},
	}
	for _, c := range cases {
		_, _, err := normalizeWriteTimes(c.start, c.end, c.tz)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want error containing %q, got %v", c.name, c.want, err)
		}
	}
}

func TestCheckStoredTimes(t *testing.T) {
	// Same instant in different text forms passes.
	got := Event{ID: "/cal/work/x.ics", Start: "2026-12-22T06:00:00Z", End: "2026-12-22T06:15:00Z"}
	if err := checkStoredTimes("2026-12-22T10:00:00+04:00", "2026-12-22T10:15:00+04:00", false, got); err != nil {
		t.Fatalf("same instant refused: %v", err)
	}
	// A local stored time is read in the event's own zone.
	got = Event{ID: "/cal/work/x.ics", Start: "2026-12-22T10:00:00", End: "2026-12-22T10:15:00", Timezone: "Asia/Dubai"}
	if err := checkStoredTimes("2026-12-22T10:00:00+04:00", "2026-12-22T10:15:00+04:00", false, got); err != nil {
		t.Fatalf("zoned local refused: %v", err)
	}
	// A different instant fails loudly and names both sides.
	got = Event{ID: "/cal/work/x.ics", Start: "2026-12-22T10:00:00Z", End: "2026-12-22T10:15:00Z"}
	err := checkStoredTimes("2026-12-22T10:00:00+04:00", "", false, got)
	if err == nil || !strings.Contains(err.Error(), "2026-12-22T10:00:00Z") || !strings.Contains(err.Error(), "+04:00") {
		t.Fatalf("mismatch not loud: %v", err)
	}
	// All-day dates compare as dates.
	got = Event{ID: "/cal/work/x.ics", Start: "2026-12-24", End: "2026-12-25", AllDay: true}
	if err := checkStoredTimes("2026-12-24", "2026-12-25", true, got); err != nil {
		t.Fatalf("all-day refused: %v", err)
	}
	err = checkStoredTimes("2026-12-24", "2026-12-26", true, got)
	if err == nil {
		t.Fatal("all-day mismatch accepted")
	}
}
