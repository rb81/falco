// Tests for automatic chat titles: how a model's reply is cleaned up before
// it is used as a name.
package app

import (
	"strings"
	"testing"
)

// TestCleanTitle checks that quotes and spacing are removed, long titles are
// shortened, and structured output is refused.
func TestCleanTitle(t *testing.T) {
	cases := map[string]string{
		"  \"Konsole  colour schemes\"\n": "Konsole colour schemes",
		"**Trip planning.**":              "Trip planning",
		`{"output":"x"}`:                  "",
		"[1,2]":                           "",
		"":                                "",
	}
	for in, want := range cases {
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
	long := cleanTitle(strings.Repeat("word ", 50))
	if n := len([]rune(long)); n > titleMaxRunes+1 {
		t.Errorf("title not shortened: %d runes", n)
	}
}
