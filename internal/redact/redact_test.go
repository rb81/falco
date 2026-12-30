// This file tests exact redaction, overlap handling, and input limits.
package redact

import (
	"strings"
	"testing"
)

// TestRedactOutputBounds checks whole-output matching and bounded marker expansion.
func TestRedactOutputBounds(t *testing.T) {
	r, err := New([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("x", MaxTextBytes-3) + "needle"
	got, err := r.RedactOutput(text)
	if err != nil || got != strings.Repeat("x", MaxTextBytes-3)+Marker {
		t.Fatal("large output did not match across the small-text ceiling")
	}
	if got, err := r.Redact(text); err == nil || got != "" {
		t.Fatal("small-text contract changed")
	}
	empty, _ := New(nil)
	if got, err := empty.RedactOutput(strings.Repeat("x", MaxOutputBytes)); err != nil || len(got) != MaxOutputBytes {
		t.Fatal("inclusive output bound rejected")
	}
	if got, err := r.RedactOutput(strings.Repeat("x", MaxOutputBytes+1)); err == nil || got != "" {
		t.Fatal("oversized input did not fail closed")
	}
	expanding, _ := New([]string{"x"})
	if got, err := expanding.RedactOutput(strings.Repeat("x ", MaxOutputBytes/2)); err == nil || got != "" {
		t.Fatal("oversized marker expansion did not fail closed")
	}
	if got, err := r.RedactOutput("\xffneedle"); err == nil || got != "" {
		t.Fatal("invalid UTF-8 did not fail closed")
	}
	var missing *Redactor
	if got, err := missing.RedactOutput("needle"); err == nil || got != "" {
		t.Fatal("nil redactor did not fail closed")
	}
}

// TestRedactMatches checks that every original match contributes to the result.
func TestRedactMatches(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		text    string
		want    string
	}{
		{"no secrets", nil, "plain", "plain"},
		{"no matches", []string{"abc"}, "plain", "plain"},
		{"repeated", []string{"abc"}, "abc abc", Marker + " " + Marker},
		{"adjacent", []string{"abc", "def"}, "abcdef", Marker},
		{"nested", []string{"bcd", "abcde"}, "xabcdey", "x" + Marker + "y"},
		{"crossing", []string{"abc", "cde"}, "xabcdey", "x" + Marker + "y"},
		{"self overlap", []string{"aba"}, "xababay", "x" + Marker + "y"},
		{"partial prefix", []string{"aab"}, "aaab!", "a" + Marker + "!"},
		{"unicode", []string{"秘密", "密碼"}, "前秘密碼後", "前" + Marker + "後"},
		{"nul", []string{"a\x00b"}, "a\x00b!", Marker + "!"},
		{"empty text", []string{"abc"}, "", ""},
		{"marker secret without a match", []string{"RED"}, "plain", "plain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.secrets)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Redact(tt.text)
			if err != nil || got != tt.want {
				t.Fatalf("Redact() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// TestRedactRejectsRecreatedSecrets checks markers and their boundaries.
func TestRedactRejectsRecreatedSecrets(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		text    string
	}{
		{"marker contains original secret", []string{"REDACTED"}, "REDACTED"},
		{"marker equals secret", []string{Marker}, Marker},
		{"marker contains another secret", []string{"needle", "RED"}, "needle"},
		{"left boundary", []string{"needle", "x[RE"}, "xneedle"},
		{"right boundary", []string{"needle", "TED]y"}, "needley"},
		{"between markers", []string{"needle", "] [R"}, "needle needle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.secrets)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Redact(tt.text)
			if err == nil || got != "" {
				t.Fatal("recreated secret did not fail closed")
			}
			if strings.Contains(err.Error(), tt.text) {
				t.Fatal("error exposed the input")
			}
		})
	}
}

// TestOrderAndCopy checks that order and later slice changes cannot change matches.
func TestOrderAndCopy(t *testing.T) {
	values := []string{"abc", "cde", "abc"}
	first, err := New(values)
	if err != nil {
		t.Fatal(err)
	}
	values[0] = "changed"
	second, err := New([]string{"cde", "abc"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Redactor{first, second} {
		got, err := r.Redact("xabcdey")
		if err != nil || got != "x"+Marker+"y" {
			t.Fatalf("unexpected result: %q, %v", got, err)
		}
	}
}

// TestSecretValidation checks inclusive limits and rejects invalid values.
func TestSecretValidation(t *testing.T) {
	maxSecret := strings.Repeat("x", MaxSecretBytes)
	totalLimit := make([]string, MaxTotalSecretBytes/MaxSecretBytes)
	for i := range totalLimit {
		totalLimit[i] = maxSecret
	}
	maxCount := make([]string, MaxSecrets)
	for i := range maxCount {
		maxCount[i] = "x"
	}
	for _, secrets := range [][]string{{maxSecret}, {strings.Repeat("é", MaxSecretBytes/2)}, totalLimit, maxCount} {
		if _, err := New(secrets); err != nil {
			t.Fatalf("valid boundary rejected: %v", err)
		}
	}
	tests := []struct {
		name    string
		secrets []string
	}{
		{"empty", []string{""}},
		{"invalid utf8", []string{"\xff"}},
		{"too long", []string{strings.Repeat("x", MaxSecretBytes+1)}},
		{"too many utf8 bytes", []string{strings.Repeat("é", MaxSecretBytes/2+1)}},
		{"too many", append(maxCount, "x")},
		{"total too large", append(totalLimit, "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := New(tt.secrets)
			if err == nil || r != nil {
				t.Fatal("invalid secrets were accepted")
			}
		})
	}
}

// TestTextValidation checks the text boundary and fails closed on invalid input.
func TestTextValidation(t *testing.T) {
	r, err := New([]string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Redact(strings.Repeat("x", MaxTextBytes))
	if err != nil || got != Marker {
		t.Fatalf("text at limit: %q, %v", got, err)
	}
	long, err := New([]string{strings.Repeat("x", MaxSecretBytes)})
	if err != nil {
		t.Fatal(err)
	}
	got, err = long.Redact(strings.Repeat("x", MaxTextBytes))
	if err != nil || got != Marker {
		t.Fatalf("overlapping long matches: %q, %v", got, err)
	}
	unicodeText := strings.Repeat("é", MaxTextBytes/2)
	got, err = r.Redact(unicodeText)
	if err != nil || got != unicodeText {
		t.Fatal("UTF-8 text at byte limit was rejected")
	}
	for _, text := range []string{"\xff", strings.Repeat("x", MaxTextBytes+1), unicodeText + "é"} {
		got, err := r.Redact(text)
		if err == nil || got != "" {
			t.Fatal("invalid text did not fail closed")
		}
	}
}

// TestErrorsDoNotIncludeInputs checks that validation errors omit supplied data.
func TestErrorsDoNotIncludeInputs(t *testing.T) {
	value := strings.Repeat("private-example", MaxTextBytes)
	_, err := New([]string{value})
	if err == nil || strings.Contains(err.Error(), value) {
		t.Fatal("secret validation error exposed the input")
	}
	r, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Redact(value)
	if err == nil || strings.Contains(err.Error(), value) {
		t.Fatal("text validation error exposed the input")
	}
}

// TestWithExtends checks that With returns a redactor matching the original
// values plus the extras, that the original is unchanged, and that the
// combined limits still apply.
func TestWithExtends(t *testing.T) {
	base, err := New([]string{"stored-secret"})
	if err != nil {
		t.Fatal(err)
	}
	extended, err := base.With("one-call-token")
	if err != nil {
		t.Fatal(err)
	}
	out, err := extended.Redact("seen stored-secret and one-call-token here")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "stored-secret") || strings.Contains(out, "one-call-token") {
		t.Fatalf("extended redactor left a secret in %q", out)
	}
	// The original redactor does not know the one-call value.
	out, err = base.Redact("one-call-token")
	if err != nil {
		t.Fatal(err)
	}
	if out != "one-call-token" {
		t.Fatalf("base redactor changed: %q", out)
	}
	// The combined list still respects the validation limits.
	if _, err := base.With(""); err == nil {
		t.Error("empty extra value accepted")
	}
}
