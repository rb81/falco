// Tests for the lazily built engine: built once on first use, retried after a
// failed build, and closed for good.
package pluginrt

import (
	"context"
	"errors"
	"testing"
)

// stubEngine is a do-nothing engine that counts closes.
type stubEngine struct{ closed int }

func (e *stubEngine) Call(context.Context, Call) (Response, error) { return Response{}, nil }
func (e *stubEngine) Close(context.Context) error                  { e.closed++; return nil }

// TestLazyEngine checks the build happens once, only when needed.
func TestLazyEngine(t *testing.T) {
	builds, fail := 0, true
	stub := &stubEngine{}
	l := NewLazyEngine(func(context.Context) (Engine, error) {
		builds++
		if fail {
			return nil, errors.New("boom")
		}
		return stub, nil
	})
	if builds != 0 {
		t.Fatal("built before use")
	}
	if _, err := l.Call(context.Background(), Call{}); err == nil {
		t.Fatal("failed build not reported")
	}
	fail = false
	for i := 0; i < 3; i++ {
		if _, err := l.Call(context.Background(), Call{}); err != nil {
			t.Fatal(err)
		}
	}
	if builds != 2 {
		t.Fatalf("built %d times", builds)
	}
	if err := l.Close(context.Background()); err != nil || stub.closed != 1 {
		t.Fatalf("close: %v %d", err, stub.closed)
	}
	if _, err := l.Call(context.Background(), Call{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: %v", err)
	}
}
