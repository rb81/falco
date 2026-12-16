// This file tests the reference registry: odd input is refused, unknown
// types look like missing items, and cards are cleaned to the limits.
package refs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestResolveRefusesOddInput checks that bad types and ids never reach a source.
func TestResolveRefusesOddInput(t *testing.T) {
	r := New()
	called := false
	r.Register("note", func(context.Context, string) (Card, error) { called = true; return Card{Title: "x"}, nil })
	for _, c := range [][2]string{{"Note", "1"}, {"note", ""}, {"note", "a/b"}, {"note", strings.Repeat("1", 65)}, {"nope", "1"}, {"", "1"}} {
		if _, err := r.Resolve(context.Background(), c[0], c[1]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q/%q: got %v, want ErrNotFound", c[0], c[1], err)
		}
	}
	if called {
		t.Fatal("a source was called with odd input")
	}
}

// TestResolveCleansCard checks the type and id are forced, long text is cut at
// a character boundary and empty fields are dropped.
func TestResolveCleansCard(t *testing.T) {
	r := New()
	r.Register("note", func(context.Context, string) (Card, error) {
		return Card{Type: "evil", ID: "other", Title: "  Hello \n world ", Body: strings.Repeat("é", MaxBody),
			Fields: []Field{{"From", "a@b.c"}, {"Empty", "  "}, {"", "no label"}}}, nil
	})
	c, err := r.Resolve(context.Background(), "note", "7")
	if err != nil {
		t.Fatal(err)
	}
	if c.Type != "note" || c.ID != "7" || c.Title != "Hello world" {
		t.Fatalf("card header: %+v", c)
	}
	if !c.Truncated || len(c.Body) > MaxBody+len("…") || !strings.HasSuffix(c.Body, "…") {
		t.Fatalf("body not cut cleanly: truncated=%v len=%d", c.Truncated, len(c.Body))
	}
	if len(c.Fields) != 1 || c.Fields[0].Label != "From" {
		t.Fatalf("fields: %+v", c.Fields)
	}
	if len([]rune(c.Preview)) > PreviewLen+1 {
		t.Fatalf("preview too long: %d", len([]rune(c.Preview)))
	}
}

// TestResolvePassesSourceError checks a source's not-found reaches the caller.
func TestResolvePassesSourceError(t *testing.T) {
	r := New()
	r.Register("note", func(context.Context, string) (Card, error) { return Card{}, ErrNotFound })
	if _, err := r.Resolve(context.Background(), "note", "1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}
