// This file tests the per-adapter access levels.
package pluginmeta

import (
	"strings"
	"testing"
)

// TestAccessLevels checks that calendar levels grow in access and that
// adapters without levels deny everything.
func TestAccessLevels(t *testing.T) {
	if got := DefaultAccess("calendar"); got != AccessRead {
		t.Fatalf("default = %q, want the least access", got)
	}
	for _, c := range []struct {
		level, class string
		want         bool
	}{
		{AccessRead, ClassRead, true},
		{AccessRead, ClassWrite, false},
		{AccessRead, ClassDelete, false},
		{AccessReadWrite, ClassWrite, true},
		{AccessReadWrite, ClassDelete, false},
		{AccessFull, ClassDelete, true},
		{"unknown", ClassRead, false},
		{AccessRead, "unknown", false},
	} {
		if got := AccessAllows("calendar", c.level, c.class); got != c.want {
			t.Errorf("AccessAllows(calendar, %q, %q) = %v, want %v", c.level, c.class, got, c.want)
		}
	}
	for _, adapter := range []string{"mcp", "inference", "nope"} {
		if AccessLevels(adapter) != nil || DefaultAccess(adapter) != "" ||
			ValidAccess(adapter, AccessRead) || AccessAllows(adapter, AccessFull, ClassRead) {
			t.Errorf("adapter %q must have no access levels", adapter)
		}
	}
}

// TestAccessLevelsAreCopies makes sure callers cannot widen a level.
func TestAccessLevelsAreCopies(t *testing.T) {
	AccessLevels("calendar")[0].Allows[0] = ClassDelete
	if AccessAllows("calendar", AccessRead, ClassDelete) {
		t.Fatal("changing the returned slice must not change the table")
	}
}

// TestCalendarAdapterAccepted checks the front matter accepts the calendar adapter.
func TestCalendarAdapterAccepted(t *testing.T) {
	src := plugin("id: cal\nname: Cal\nversion: 1.0.0\nadapter: calendar\npurpose: Test.\npermissions:\n  helpers: [log]\n")
	if _, err := Parse(strings.NewReader(src)); err != nil {
		t.Fatal(err)
	}
}
