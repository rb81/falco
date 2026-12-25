// Tests for the tool alias rules used to show MCP tools to models.
package workertools

import (
	"regexp"
	"strings"
	"testing"
)

// TestAlias checks that aliases are valid, bounded, stable and injective:
// two distinct (serverID, name) pairs never produce the same alias, because
// every alias carries a hash of the full identity.
func TestAlias(t *testing.T) {
	valid := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

	// Every alias carries the identity hash suffix, even for clean short names.
	plain := Alias("exa", "web_search")
	if !valid.MatchString(plain) || !strings.HasPrefix(plain, "exa__web_search_") {
		t.Fatalf("plain alias missing identity suffix: %s", plain)
	}

	// Sanitised variants of the same name get different aliases (injective).
	a, b := Alias("s", "a.b"), Alias("s", "a b")
	if a == b || !valid.MatchString(a) || !valid.MatchString(b) {
		t.Fatalf("sanitised aliases collide or are invalid: %s %s", a, b)
	}

	// A name that already looks like a sanitised alias still gets its own
	// distinct hash: Alias("s","a.b") and Alias("s","a_b") must differ.
	if Alias("s", "a.b") == Alias("s", "a_b") {
		t.Fatal("sanitised name collides with pre-sanitised name")
	}

	// Long aliases are valid, stable and distinct.
	long := Alias("server", strings.Repeat("x", 200))
	if !valid.MatchString(long) || long != Alias("server", strings.Repeat("x", 200)) {
		t.Fatalf("long alias invalid or unstable: %s", long)
	}
	if Alias("server", strings.Repeat("x", 200)) == Alias("server", strings.Repeat("x", 201)) {
		t.Fatal("long aliases collide")
	}

	// Different serverIDs never collide.
	if Alias("srv1", "tool") == Alias("srv2", "tool") {
		t.Fatal("cross-server aliases collide")
	}
}
