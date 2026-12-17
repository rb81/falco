// This file tests the model prefixes and the vector helpers.
package embed

import (
	"math"
	"strings"
	"testing"
)

// TestPrepare checks the exact text the model reads for each kind.
func TestPrepare(t *testing.T) {
	m, _ := Lookup("embeddinggemma-2-q8")
	if got := m.Prepare(Query, "ignored", "why late?"); got != "task: search result | query: why late?" {
		t.Fatalf("query: %q", got)
	}
	if got := m.Prepare(Document, "", "body"); got != "title: none | text: body" {
		t.Fatalf("untitled: %q", got)
	}
	// A title cannot add a field separator or a line break.
	if got := m.Prepare(Document, "a | text: b\nc", "body"); got != "title: a text: b c | text: body" {
		t.Fatalf("titled: %q", got)
	}
	long := m.Prepare(Document, strings.Repeat("é", 200), "x")
	if title := strings.TrimSuffix(strings.TrimPrefix(long, "title: "), " | text: x"); len(title) > maxTitleBytes {
		t.Fatalf("title not cut: %d", len(title))
	}
}

// TestShorten checks that a cut vector is scaled back to length one and that
// bad input is refused.
func TestShorten(t *testing.T) {
	v, err := Shorten([]float32{3, 4, 12, 0}, 2)
	if err != nil || len(v) != 2 || math.Abs(float64(Dot(v, v))-1) > 1e-6 || math.Abs(float64(v[0])-0.6) > 1e-6 {
		t.Fatalf("shorten: %v, %v", v, err)
	}
	if _, err := Shorten([]float32{1, 2}, 3); err == nil {
		t.Fatal("a longer size was accepted")
	}
	if _, err := Shorten([]float32{float32(math.NaN()), 1}, 2); err == nil {
		t.Fatal("NaN was accepted")
	}
	if z, err := Shorten([]float32{0, 0}, 2); err != nil || z[0] != 0 {
		t.Fatalf("zero vector: %v, %v", z, err)
	}
}

// TestPackRoundTrip checks the database encoding.
func TestPackRoundTrip(t *testing.T) {
	in := []float32{0.5, -1.25, 3}
	out, err := Unpack(Pack(in))
	if err != nil || len(out) != 3 || out[1] != -1.25 {
		t.Fatalf("round trip: %v, %v", out, err)
	}
	if _, err := Unpack([]byte{1, 2, 3}); err == nil {
		t.Fatal("a partial float was accepted")
	}
}
