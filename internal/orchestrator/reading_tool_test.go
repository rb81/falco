// Tests for the chat agent's web-reading tools: result framing, the mutating
// flags, which failures come back as feedback, and the tools list hiding when
// no reading account can read.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/reading"
)

// fakeReading is a stub ReadingService.
type fakeReading struct {
	available   bool
	fetchResult reading.FetchResult
	fetchErr    error
	readResult  reading.ReadResult
	readErr     error
}

func (f *fakeReading) Available(ctx context.Context) bool { return f.available }

func (f *fakeReading) Fetch(ctx context.Context, instanceID, rawURL string) (reading.FetchResult, error) {
	return f.fetchResult, f.fetchErr
}

func (f *fakeReading) Read(ctx context.Context, instanceID, id string, start, count int) (reading.ReadResult, error) {
	return f.readResult, f.readErr
}

func TestReadingToolFetch(t *testing.T) {
	ctx := context.Background()
	fake := &fakeReading{available: true, fetchResult: reading.FetchResult{
		InstanceID: "web-reader", ID: "abc", Title: "Page", URL: "https://example.com/a",
		Chars: 100, Parts: 2, Excerpt: "hello",
	}}
	l := &Loop{reading: fake}
	value, mutating, err := l.readingTool(ctx, "web_fetch", []byte(`{"url":"https://example.com/a"}`))
	if err != nil || !mutating {
		t.Fatalf("web_fetch: mutating=%v err=%v", mutating, err)
	}
	res := value.(reading.FetchResult)
	if res.ID != "abc" || res.Parts != 2 {
		t.Fatalf("web_fetch result: %+v", res)
	}

	// An address that needs approval comes back as feedback, not a failure.
	fake.fetchErr = &reading.ApprovalNeededError{URL: "https://example.com/b", Host: "example.com", Port: 443, RequestID: 7}
	_, mutating, err = l.readingTool(ctx, "web_fetch", []byte(`{"url":"https://example.com/b"}`))
	var feedback readingFeedback
	if !errors.As(err, &feedback) || mutating {
		t.Fatalf("approval needed: mutating=%v err=%v", mutating, err)
	}
	if msg, ok := recoverableOperationError(err); !ok || !strings.Contains(msg, "Review page") {
		t.Fatalf("feedback not recoverable or unclear: %q %v", msg, ok)
	}

	// A plugin failure may have stored parts: it stays mutating (uncertain).
	fake.fetchErr = fmt.Errorf("%w: boom", reading.ErrPlugin)
	_, mutating, err = l.readingTool(ctx, "web_fetch", []byte(`{"url":"https://example.com/c"}`))
	if !mutating || err == nil {
		t.Fatalf("plugin failure should be mutating: mutating=%v err=%v", mutating, err)
	}

	// Without a reading service the tool says so.
	l = &Loop{}
	if _, _, err := l.readingTool(ctx, "web_fetch", []byte(`{"url":"https://example.com/a"}`)); err == nil ||
		!strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("no service: %v", err)
	}
}

func TestReadingToolRead(t *testing.T) {
	ctx := context.Background()
	fake := &fakeReading{available: true, readResult: reading.ReadResult{
		InstanceID: "web-reader", ID: "abc", Title: "Page", URL: "https://example.com/a",
		Start: 1, Count: 2, TotalParts: 3,
		Parts: []reading.ReadPart{{Part: 1, Text: "one"}, {Part: 2, Text: "two"}},
	}}
	l := &Loop{reading: fake}
	value, mutating, err := l.readingTool(ctx, "web_read", []byte(`{"id":"abc","start":1,"count":2}`))
	if err != nil || mutating {
		t.Fatalf("web_read: mutating=%v err=%v", mutating, err)
	}
	res := value.(reading.ReadResult)
	if res.TotalParts != 3 || len(res.Parts) != 2 {
		t.Fatalf("web_read result: %+v", res)
	}
	// An unknown page is plain feedback.
	fake.readErr = reading.ErrNotFound
	_, mutating, err = l.readingTool(ctx, "web_read", []byte(`{"id":"nope"}`))
	var feedback readingFeedback
	if !errors.As(err, &feedback) || mutating {
		t.Fatalf("not found: mutating=%v err=%v", mutating, err)
	}
	if _, ok := recoverableOperationError(err); !ok {
		t.Fatal("not-found feedback should be recoverable")
	}
	// Bad arguments are refused before the service runs.
	if _, _, err := l.readingTool(ctx, "web_read", []byte(`{"start":1}`)); err == nil ||
		!strings.Contains(err.Error(), "missing required") {
		t.Fatalf("missing id: %v", err)
	}
}

func TestReadingToolsHidden(t *testing.T) {
	ctx := context.Background()
	// Without a reading service the tools are not offered.
	l := &Loop{}
	tools, err := l.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "web_fetch" || tool.Name == "web_read" {
			t.Fatalf("web tools offered without a reading service: %v", tool.Name)
		}
	}
	// With an available service they are.
	l = &Loop{reading: &fakeReading{available: true}}
	tools, err = l.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		seen[tool.Name] = true
	}
	if !seen["web_fetch"] || !seen["web_read"] {
		t.Fatalf("web tools missing with an available service: %v", seen)
	}
	// With a service that cannot read right now they stay hidden.
	l = &Loop{reading: &fakeReading{available: false}}
	tools, err = l.tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "web_fetch" || tool.Name == "web_read" {
			t.Fatalf("web tools offered while unavailable: %v", tool.Name)
		}
	}
}
