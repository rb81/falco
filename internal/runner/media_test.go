// This file tests that a worker's generated media is stored with its result,
// and that a rejected item never costs the user the worker's text answer.
package runner

import (
	"context"
	"strings"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/results"
	"falco/internal/workers"
)

// runMedia runs a one-step worker that completes with the given media and
// returns the stored result text.
func runMedia(t *testing.T, media []artifacts.Item) string {
	t.Helper()
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 4096, MaxBytes: 1 << 16})
	w, err := ws.Create(ctx, workers.Definition{Goal: "g", Model: "m", MaxToolCalls: 2, MaxSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		return Turn{Complete: &Completion{Output: "the picture", Summary: "made it", Media: media}}, nil
	})
	r, err := New(ctx, ws, rs, model, toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }), 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := ws.Get(ctx, w.ID)
	if got.Status != workers.Completed || got.ResultID == "" {
		t.Fatalf("status %s (%s)", got.Status, got.Reason)
	}
	chunks, err := rs.Read(ctx, got.ResultID, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, c := range chunks {
		text.WriteString(c.Text)
	}
	return text.String()
}

// TestWorkerStoresMedia checks the stored text names the artifact, not its bytes.
func TestWorkerStoresMedia(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	text := runMedia(t, []artifacts.Item{{Data: png, Alt: "a cat"}})
	if !strings.Contains(text, "the picture") || !strings.Contains(text, "artifact:") || !strings.Contains(text, "image/png") {
		t.Fatalf("text: %q", text)
	}
}

// TestWorkerKeepsTextWhenMediaRejected checks an SVG is dropped, not stored, and says so.
func TestWorkerKeepsTextWhenMediaRejected(t *testing.T) {
	text := runMedia(t, []artifacts.Item{{Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}})
	if !strings.Contains(text, "the picture") || strings.Contains(text, "artifact:") || !strings.Contains(text, "discarded") {
		t.Fatalf("text: %q", text)
	}
}
