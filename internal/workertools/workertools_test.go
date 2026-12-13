// Tests for the tool alias rules used to show MCP tools to models.
package workertools

import (
	"regexp"
	"strings"
	"testing"
)

// TestAlias checks that aliases are valid, bounded, stable and collision-resistant.
func TestAlias(t *testing.T) {
	valid := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	if got := Alias("exa", "web_search"); got != "exa__web_search" {
		t.Fatalf("plain alias changed: %s", got)
	}
	a, b := Alias("s", "a.b"), Alias("s", "a b")
	if a == b || !valid.MatchString(a) || !valid.MatchString(b) {
		t.Fatalf("sanitised aliases collide or are invalid: %s %s", a, b)
	}
	long := Alias("server", strings.Repeat("x", 200))
	if !valid.MatchString(long) || long != Alias("server", strings.Repeat("x", 200)) {
		t.Fatalf("long alias invalid or unstable: %s", long)
	}
	if Alias("server", strings.Repeat("x", 200)) == Alias("server", strings.Repeat("x", 201)) {
		t.Fatal("long aliases collide")
	}
}
