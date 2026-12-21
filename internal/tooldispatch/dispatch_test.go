// Tests for worker tool authorization, identity binding and revocation.
package tooldispatch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

// TestAuthorizedCorePreparation checks live policy before loading and blocks execution on failure.
func TestAuthorizedCorePreparation(t *testing.T) {
	ctx := context.Background()
	var executions, preparations int
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		executions++
		return "result", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	prepare := func() error { preparations++; return nil }
	if err := d.WithAuthorized(ctx, w.ID, "search", prepare); !errors.Is(err, ErrDenied) || preparations != 0 {
		t.Fatalf("unapproved core use: %v, %d", err, preparations)
	}
	if _, err := d.CallWith(ctx, w.ID, "search", []byte(`{}`), prepare); !errors.Is(err, ErrDenied) || preparations != 0 {
		t.Fatalf("unapproved related use: %v, %d", err, preparations)
	}
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	if err := d.WithAuthorized(ctx, w.ID, "search", prepare); err != nil || executions != 0 {
		t.Fatalf("explicit use executed tool: %v, %d", err, executions)
	}
	failed := errors.New("bundle unavailable")
	if _, err := d.CallWith(ctx, w.ID, "search", []byte(`{}`), func() error { return failed }); !errors.Is(err, failed) || executions != 0 {
		t.Fatalf("failed preparation dispatched: %v, %d", err, executions)
	}
	if _, err := d.CallWith(ctx, w.ID, "search", []byte(`{}`), prepare); err != nil || executions != 1 {
		t.Fatalf("approved prepared dispatch: %v, %d", err, executions)
	}
}

// TestCoreUseHoldsRevocationGuard prevents approval removal while skill-bearing inference runs.
func TestCoreUseHoldsRevocationGuard(t *testing.T) {
	ctx := context.Background()
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		t.Fatal("core use executed a tool")
		return "", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	done := make(chan error, 1)
	go func() {
		done <- d.WithAuthorizedNames(ctx, w.ID, []string{"search"}, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("core use did not start")
	}
	revoked := make(chan bool, 1)
	go func() { revoked <- d.Revoke(tool) }()
	deadline := time.After(5 * time.Second)
	for {
		d.gate.mu.Lock()
		waiting, changed := d.gate.waiting, d.gate.changed
		d.gate.mu.Unlock()
		if waiting > 0 {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("revocation did not wait")
		}
	}
	select {
	case <-revoked:
		t.Fatal("revocation overtook core use")
	default:
	}
	once.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !<-revoked {
		t.Fatal("approval was not removed")
	}
	if err := d.WithAuthorized(ctx, w.ID, "search", func() error { t.Fatal("revoked core callback"); return nil }); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked core use: %v", err)
	}
}

// executorFunc supplies a controllable executor for dispatcher tests.
type executorFunc func(context.Context, string, toolpolicy.Tool, []byte) (string, error)

// notifyingContext signals when a dispatch begins waiting on cancellation.
type notifyingContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

// Done exposes cancellation and signals that the gate is waiting.
func (c *notifyingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

// Execute forwards the invocation to the test function.
func (f executorFunc) Execute(ctx context.Context, id string, tool toolpolicy.Tool, args []byte) (string, error) {
	return f(ctx, id, tool, args)
}

// TestArgumentsRejectsInvalidObjects prevents direct callers from bypassing runner limits.
func TestArgumentsRejectsInvalidObjects(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	store, d, tool := setup(t, executorFunc(func(_ context.Context, _ string, _ toolpolicy.Tool, _ []byte) (string, error) {
		calls.Add(1)
		return "ok", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	largeObject := `{"s":"` + strings.Repeat("x", MaxArgsBytes-8) + `"}`
	for _, args := range [][]byte{
		nil, []byte(" "), []byte("null"), []byte("[]"), []byte(`"object"`),
		[]byte(`{"a":}`), []byte(`{} {}`), []byte{'{', '"', 0xff, '"', ':', '1', '}'},
		[]byte(largeObject + " "),
	} {
		if _, err := d.Call(ctx, w.ID, "search", args); !errors.Is(err, ErrInvalidArgs) {
			t.Fatalf("invalid input of %d bytes: %v", len(args), err)
		}
	}
	for _, args := range []string{`{}`, " \n{\"a\":[1,true]} \t", largeObject} {
		if _, err := d.Call(ctx, w.ID, "search", []byte(args)); err != nil {
			t.Fatalf("valid input of %d bytes: %v", len(args), err)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("executor calls: %d", calls.Load())
	}
}

// TestWaitingCallCancellation ensures cancellation does not let calls overtake revocation.
func TestWaitingCallCancellation(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		return "ok", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); first <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first dispatch did not start")
	}
	revoked := make(chan bool, 1)
	go func() { revoked <- d.Revoke(tool) }()
	// Observe the pending writer rather than relying on goroutine scheduling.
	deadline := time.After(5 * time.Second)
	for {
		d.gate.mu.Lock()
		waiting, changed := d.gate.waiting, d.gate.changed
		d.gate.mu.Unlock()
		if waiting > 0 {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("revocation did not start waiting")
		}
	}
	baseCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	waitCtx := &notifyingContext{Context: baseCtx, waiting: make(chan struct{})}
	cancelled := make(chan error, 1)
	go func() { _, err := d.Call(waitCtx, w.ID, "search", []byte(`{}`)); cancelled <- err }()
	select {
	case <-waitCtx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not wait for revocation")
	}
	cancel()
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting call returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled call remained blocked behind revocation")
	}
	later := make(chan error, 1)
	laterCtx := &notifyingContext{Context: ctx, waiting: make(chan struct{})}
	go func() { _, err := d.Call(laterCtx, w.ID, "search", []byte(`{}`)); later <- err }()
	select {
	case <-laterCtx.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("later call did not wait for revocation")
	}
	select {
	case <-revoked:
		t.Fatal("revocation returned before the in-flight call")
	case <-later:
		t.Fatal("later call overtook revocation")
	case <-time.After(50 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if !<-revoked {
		t.Fatal("approval was not revoked")
	}
	if err := <-later; !errors.Is(err, ErrDenied) {
		t.Fatalf("later call after revocation: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("executor calls: %d", calls.Load())
	}
}

// setup creates an isolated in-memory store and a configured tool.
func setup(t *testing.T, executor Executor) (*workers.Store, *Dispatcher, toolpolicy.Tool) {
	t.Helper()
	store, err := workers.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tool := toolpolicy.Tool{ServerID: "server-1", Name: "lookup", Version: "1", Definition: []byte(`{"type":"object"}`)}
	d, err := New(store, executor, []Binding{{Name: "search", Tool: tool}})
	if err != nil {
		t.Fatal(err)
	}
	return store, d, tool
}

// worker creates a queued worker with a selected tool scope.
func worker(t *testing.T, store *workers.Store, tools ...string) workers.Worker {
	t.Helper()
	w, err := store.Create(context.Background(), workers.Definition{
		Goal: "test", Model: "test", Tools: tools, MaxToolCalls: 2, MaxSeconds: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// claim claims the queued worker before checking dispatch eligibility.
func claim(t *testing.T, store *workers.Store) {
	t.Helper()
	if _, err := store.ClaimNext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestDenyAndWorkerState verifies both approval and current worker eligibility.
func TestDenyAndWorkerState(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	store, d, tool := setup(t, executorFunc(func(_ context.Context, _ string, _ toolpolicy.Tool, _ []byte) (string, error) {
		calls.Add(1)
		return "ok", nil
	}))
	w := worker(t, store, "search")
	assertDenied := func(id, name string) {
		t.Helper()
		if _, err := d.Call(ctx, id, name, []byte(`{}`)); !errors.Is(err, ErrDenied) {
			t.Fatalf("call %q: %v", name, err)
		}
	}
	assertDenied(w.ID, "search") // Configuration is not approval.
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	assertDenied(w.ID, "search") // Queued.
	claim(t, store)
	assertDenied(w.ID, "unknown")
	if _, err := d.Call(ctx, "missing", "search", []byte(`{}`)); !errors.Is(err, workers.ErrNotFound) {
		t.Fatalf("missing worker: %v", err)
	}
	if result, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); err != nil || result != "ok" {
		t.Fatalf("authorized call: %q, %v", result, err)
	}
	if err := store.RequestStop(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	assertDenied(w.ID, "search")
	if err := store.Finish(ctx, w.ID, workers.Stopped, "", "", ""); err != nil {
		t.Fatal(err)
	}
	assertDenied(w.ID, "search")
	outside := worker(t, store, "other")
	claim(t, store)
	assertDenied(outside.ID, "search")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.Call(cancelled, outside.ID, "search", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("executor calls: %d", calls.Load())
	}
}

// TestIdentityAndCopies ensures approval binds exact bytes and callers cannot mutate bindings.
func TestIdentityAndCopies(t *testing.T) {
	ctx := context.Background()
	var received toolpolicy.Tool
	store, d, original := setup(t, executorFunc(func(_ context.Context, _ string, tool toolpolicy.Tool, args []byte) (string, error) {
		received = copyTool(tool)
		tool.Definition[0] = 'x'
		args[0] = 'x'
		return "ok", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	for _, changed := range []toolpolicy.Tool{
		{ServerID: "server-2", Name: original.Name, Version: original.Version, Definition: original.Definition},
		{ServerID: original.ServerID, Name: "other", Version: original.Version, Definition: original.Definition},
		{ServerID: original.ServerID, Name: original.Name, Version: "2", Definition: original.Definition},
		{ServerID: original.ServerID, Name: original.Name, Version: original.Version, Definition: []byte(`{ "type":"object"}`)},
	} {
		if err := d.Approve(changed); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); !errors.Is(err, ErrDenied) {
			t.Fatalf("changed identity authorized: %v", err)
		}
	}
	if err := d.Approve(original); err != nil {
		t.Fatal(err)
	}
	original.Definition[0] = 'x' // The source binding is not retained.
	args := []byte(`{}`)
	for i := 0; i < 2; i++ {
		if _, err := d.Call(ctx, w.ID, "search", args); err != nil {
			t.Fatal(err)
		}
		if string(received.Definition) != `{"type":"object"}` || string(args) != `{}` {
			t.Fatalf("binding or arguments mutated: %s %s", received.Definition, args)
		}
	}
}

// TestInvalidBindings rejects invalid or ambiguous names and targets.
func TestInvalidBindings(t *testing.T) {
	executor := executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) { return "", nil })
	store, _, tool := setup(t, executor)
	other := tool
	other.ServerID = "server-2"
	for _, bindings := range [][]Binding{
		{{Name: "", Tool: tool}},
		{{Name: " a", Tool: tool}},
		{{Name: "a", Tool: tool}, {Name: "a", Tool: other}},
		{{Name: "a", Tool: tool}, {Name: "b", Tool: tool}},
		{{Name: "a", Tool: tool}, {Name: "b", Tool: toolpolicy.Tool{ServerID: tool.ServerID, Name: tool.Name, Version: "2", Definition: tool.Definition}}},
		{{Name: "a", Tool: toolpolicy.Tool{ServerID: "bad", Name: "tool", Definition: []byte(`[]`)}}},
	} {
		if _, err := New(store, executor, bindings); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("invalid bindings accepted: %#v, %v", bindings, err)
		}
	}
}

// TestRevocationWaits verifies revocation covers the entire in-flight executor call.
func TestRevocationWaits(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan struct{}, 3), make(chan struct{})
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		entered <- struct{}{}
		<-release
		return "ok", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() { _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); finished <- err }()
	}
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("dispatches did not run concurrently")
		}
	}
	revoked := make(chan bool, 1)
	started := make(chan struct{})
	go func() { close(started); revoked <- d.Revoke(tool) }()
	<-started
	select {
	case <-revoked:
		t.Fatal("revocation returned before the executor finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 3; i++ {
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
	}
	if !<-revoked {
		t.Fatal("approval was not revoked")
	}
	if _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); !errors.Is(err, ErrDenied) {
		t.Fatalf("call after revocation: %v", err)
	}
}

// TestStoreAndExecutorErrors confirms failures never become successful dispatches.
func TestStoreAndExecutorErrors(t *testing.T) {
	ctx := context.Background()
	executorError := errors.New("executor failed")
	var calls atomic.Int32
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		calls.Add(1)
		return "", executorError
	}))
	w := worker(t, store, "search")
	claim(t, store)
	if err := d.Approve(tool); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); !errors.Is(err, executorError) {
		t.Fatalf("executor error: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); err == nil {
		t.Fatal("closed store allowed dispatch")
	}
	if calls.Load() != 1 {
		t.Fatalf("executor calls: %d", calls.Load())
	}
}

// TestBulkRevocation verifies both broad revocation paths deny later calls.
func TestBulkRevocation(t *testing.T) {
	ctx := context.Background()
	store, d, tool := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		return "ok", nil
	}))
	w := worker(t, store, "search")
	claim(t, store)
	for _, revoke := range []func() int{
		func() int { return d.RevokeTool(tool.ServerID, tool.Name) },
		func() int { return d.RevokeServer(tool.ServerID) },
	} {
		if err := d.Approve(tool); err != nil {
			t.Fatal(err)
		}
		if revoke() != 1 {
			t.Fatal("approval was not revoked")
		}
		if _, err := d.Call(ctx, w.ID, "search", []byte(`{}`)); !errors.Is(err, ErrDenied) {
			t.Fatalf("call after revocation: %v", err)
		}
	}
}

// TestBindAfterStart checks that a tool added while the app runs can be
// approved and called, that a new version replaces the old one, and that one
// server tool cannot get two names.
func TestBindAfterStart(t *testing.T) {
	ctx := context.Background()
	store, d, _ := setup(t, executorFunc(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		return "ok", nil
	}))
	w := worker(t, store, "late")
	claim(t, store)
	late := toolpolicy.Tool{ServerID: "server-2", Name: "fetch", Version: "1", Definition: []byte(`{"type":"object"}`)}
	if _, err := d.Call(ctx, w.ID, "late", []byte(`{}`)); !errors.Is(err, ErrDenied) {
		t.Fatalf("unbound tool: %v", err)
	}
	if err := d.Bind(Binding{Name: "late", Tool: late}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Call(ctx, w.ID, "late", []byte(`{}`)); !errors.Is(err, ErrDenied) {
		t.Fatalf("bound but unapproved tool: %v", err)
	}
	if err := d.Approve(late); err != nil {
		t.Fatal(err)
	}
	if out, err := d.Call(ctx, w.ID, "late", []byte(`{}`)); err != nil || out != "ok" {
		t.Fatalf("approved tool: %q, %v", out, err)
	}
	v2 := late
	v2.Version = "2"
	if err := d.Bind(Binding{Name: "late", Tool: v2}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Call(ctx, w.ID, "late", []byte(`{}`)); !errors.Is(err, ErrDenied) {
		t.Fatalf("new version must need its own approval: %v", err)
	}
	if err := d.Bind(Binding{Name: "other-name", Tool: late}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("second name for one tool: %v", err)
	}
}

// TestUnwrapJSONStrings checks that a stringified array or object is repaired
// only where the schema declares that kind.
func TestUnwrapJSONStrings(t *testing.T) {
	def := []byte(`{"input_schema":{"properties":{"attendees":{"type":"array"},"opts":{"type":"object"},"title":{"type":"string"}}}}`)
	got := unwrapJSONStrings(def, []byte(`{"attendees":"[{\"email\":\"a@b.c\"}]","title":"[x]","opts":"[1]"}`))
	want := `{"attendees":[{"email":"a@b.c"}],"opts":"[1]","title":"[x]"}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
	plain := []byte(`{"attendees":[1]}`)
	if string(unwrapJSONStrings(def, plain)) != string(plain) {
		t.Fatal("native array must pass unchanged")
	}
}
