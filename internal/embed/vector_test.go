// This file tests the model prefixes and the vector helpers.
package embed

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestPrepare checks the exact text each model reads for each kind.
func TestPrepare(t *testing.T) {
	jina, _ := Lookup("jina-embeddings-v5-text-small-q8")
	if got := jina.Prepare(Query, "ignored", "why late?"); got != "Query: why late?" {
		t.Fatalf("query: %q", got)
	}
	if got := jina.Prepare(Document, "", "body"); got != "Document: body" {
		t.Fatalf("untitled: %q", got)
	}
	if got := jina.Prepare(Document, "a\nb  c", "body"); got != "Document: a b c\n\nbody" {
		t.Fatalf("titled: %q", got)
	}
	qwen, _ := Lookup("qwen3-embedding-0.6b-q8")
	if got := qwen.Prepare(Query, "", "q"); !strings.HasPrefix(got, "Instruct: ") || !strings.HasSuffix(got, "\nQuery:q") {
		t.Fatalf("qwen query: %q", got)
	}
	if got := qwen.Prepare(Document, "", "body"); got != "body" {
		t.Fatalf("qwen document must have no prefix: %q", got)
	}
	long := qwen.Prepare(Document, strings.Repeat("é", 200), "x")
	if title := strings.TrimSuffix(long, "\n\nx"); len(title) > maxTitleBytes {
		t.Fatalf("title not cut: %d", len(title))
	}
}

// TestCatalogue checks every model is well formed: a pinned hash and size, a
// known pooling, and a default size that the model supports.
func TestCatalogue(t *testing.T) {
	if len(Models()) != 3 || DefaultModelID() != "qwen3-embedding-0.6b-q8" {
		t.Fatalf("unexpected catalogue: %d models, default %s", len(Models()), DefaultModelID())
	}
	for _, m := range Models() {
		if len(m.SHA256) != 64 || m.Bytes <= 0 || !strings.HasPrefix(m.URL, "https://") || len(m.ID) > 64 {
			t.Errorf("%s: bad pin", m.ID)
		}
		if m.Pooling != "last" && m.Pooling != "cls" && m.Pooling != "mean" {
			t.Errorf("%s: pooling %q", m.ID, m.Pooling)
		}
		if !m.ValidDims(m.DefaultDims) {
			t.Errorf("%s: default size %d not supported", m.ID, m.DefaultDims)
		}
	}
}

// TestSplitPieces checks long text is cut at natural breaks, inside the size,
// without losing text or splitting a character, and that the limit applies.
func TestSplitPieces(t *testing.T) {
	if got := splitPieces("short", 100, 1000); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short text: %q", got)
	}
	text := strings.Repeat("word ", 100) + "\n\n" + strings.Repeat("é", 300)
	pieces := splitPieces(text, 120, 10000)
	if len(pieces) < 4 {
		t.Fatalf("expected several pieces, got %d", len(pieces))
	}
	var joined string
	for _, p := range pieces {
		if len(p) > 120 || !utf8.ValidString(p) {
			t.Fatalf("bad piece (%d bytes, valid %v)", len(p), utf8.ValidString(p))
		}
		joined += p
	}
	if strings.ReplaceAll(strings.ReplaceAll(joined, " ", ""), "\n", "") != strings.ReplaceAll(strings.ReplaceAll(text, " ", ""), "\n", "") {
		t.Fatal("text was lost or changed")
	}
	if got := splitPieces(strings.Repeat("a", 5000), 1000, 2500); len(got) != 3 {
		t.Fatalf("limit not applied: %d pieces", len(got))
	}
}

// TestJoinPieces checks pieces are averaged into one unit vector.
func TestJoinPieces(t *testing.T) {
	v := joinPieces([][]float32{{1, 0}, {0, 1}}, 2)
	n, _ := Shorten(v, 2)
	if math.Abs(float64(n[0])-math.Sqrt2/2) > 1e-6 || math.Abs(float64(n[1])-math.Sqrt2/2) > 1e-6 {
		t.Fatalf("average = %v", n)
	}
	if one := joinPieces([][]float32{{3, 4}}, 2); one[0] != 3 {
		t.Fatalf("a single piece must pass through: %v", one)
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
