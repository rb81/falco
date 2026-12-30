// This file tests the download queue: first-in first-out order, one download
// at a time, cancelling a waiting and a running download, a failure that does
// not block the queue, duplicate requests and the queue bound.
package voice

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/pluginmeta"
)

// gateNet serves bytes like fakeNet but holds every request for a path until
// that path is released, and records the order requests started and how many
// ran at once. A held request ends when its context is cancelled.
type gateNet struct {
	mu      sync.Mutex
	data    map[string][]byte
	gates   map[string]chan struct{}
	started []string
	now     int
	maxNow  int
}

// newGateNet serves the given files, every path gated until release.
func newGateNet(files map[string][]byte) *gateNet {
	g := &gateNet{data: map[string][]byte{}, gates: map[string]chan struct{}{}}
	for k, v := range files {
		g.data["https://models.example.com/r/"+k] = v
		g.gates[k] = make(chan struct{})
	}
	return g
}

// release lets requests for a path through.
func (g *gateNet) release(name string) { close(g.gates[name]) }

// order returns the paths in the order their requests started.
func (g *gateNet) order() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.started...)
}

// Fetch waits at the gate, then serves the whole file.
func (g *gateNet) Fetch(ctx context.Context, rawURL string, _, _ int64, _ []string) (*FetchResponse, error) {
	name := strings.TrimPrefix(rawURL, "https://models.example.com/r/")
	g.mu.Lock()
	g.started = append(g.started, name)
	g.now++
	g.maxNow = max(g.maxNow, g.now)
	gate := g.gates[name]
	g.mu.Unlock()
	defer func() { g.mu.Lock(); g.now--; g.mu.Unlock() }()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b, ok := g.data[rawURL]
	if !ok {
		return &FetchResponse{Status: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	return &FetchResponse{Status: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
}

// queueSetup creates a downloader and one single-file plugin per name.
func queueSetup(t *testing.T, names ...string) (*Downloader, *gateNet, map[string]*pluginmeta.Voice) {
	t.Helper()
	files := map[string][]byte{}
	metas := map[string]*pluginmeta.Voice{}
	for _, n := range names {
		files[n] = []byte("data of " + n)
		metas[n] = voiceFor(map[string][]byte{n: files[n]})
	}
	g := newGateNet(files)
	d := NewDownloader(NewFiles(t.TempDir()), g)
	t.Cleanup(d.Close)
	return d, g, metas
}

// start queues a plugin and fails the test on error.
func start(t *testing.T, d *Downloader, id string, v *pluginmeta.Voice) {
	t.Helper()
	if err := d.Start(id, modelOf(v), nil, []string{"models.example.com"}); err != nil {
		t.Fatalf("start %s: %v", id, err)
	}
}

// until polls a condition for up to five seconds.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestQueueRunsInOrderOneAtATime queues three models behind a held first one
// and checks positions, order and that never two run together.
func TestQueueRunsInOrderOneAtATime(t *testing.T) {
	d, g, m := queueSetup(t, "a", "b", "c")
	for _, id := range []string{"a", "b", "c"} {
		start(t, d, id, m[id])
	}
	until(t, "a to run", func() bool { return d.Status("a", modelOf(m["a"])).State == "downloading" })
	if s := d.Status("b", modelOf(m["b"])); s.State != "queued" || s.Position != 1 {
		t.Fatalf("b: %+v", s)
	}
	if s := d.Status("c", modelOf(m["c"])); s.State != "queued" || s.Position != 2 {
		t.Fatalf("c: %+v", s)
	}
	for _, id := range []string{"a", "b", "c"} {
		g.release(id)
	}
	until(t, "all ready", func() bool {
		return d.Status("a", modelOf(m["a"])).State == "ready" && d.Status("b", modelOf(m["b"])).State == "ready" && d.Status("c", modelOf(m["c"])).State == "ready"
	})
	if got := strings.Join(g.order(), ","); got != "a,b,c" {
		t.Fatalf("order %s", got)
	}
	if g.maxNow != 1 {
		t.Fatalf("%d downloads ran at once", g.maxNow)
	}
}

// TestQueueCancel cancels a waiting download (it never runs) and a running one
// (it stops, keeps nothing marked as failed and the next one still runs).
func TestQueueCancel(t *testing.T) {
	d, g, m := queueSetup(t, "a", "b", "c")
	for _, id := range []string{"a", "b", "c"} {
		start(t, d, id, m[id])
	}
	until(t, "a to run", func() bool { return d.Status("a", modelOf(m["a"])).State == "downloading" })
	if err := d.Cancel("b"); err != nil {
		t.Fatal(err)
	}
	if s := d.Status("b", modelOf(m["b"])); s.State != "none" {
		t.Fatalf("cancelled waiting b: %+v", s)
	}
	if s := d.Status("c", modelOf(m["c"])); s.Position != 1 {
		t.Fatalf("c did not move up: %+v", s)
	}
	if err := d.Cancel("a"); err != nil {
		t.Fatal(err)
	}
	g.release("c")
	until(t, "c ready", func() bool { return d.Status("c", modelOf(m["c"])).State == "ready" })
	if s := d.Status("a", modelOf(m["a"])); s.State != "none" || s.Error != "" {
		t.Fatalf("cancelled running a: %+v", s)
	}
	if strings.Contains(strings.Join(g.order(), ","), "b") {
		t.Fatal("the cancelled waiting download ran")
	}
	if err := d.Cancel("a"); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("cancel of an idle model: %v", err)
	}
}

// TestQueueFailureDoesNotBlock makes the first download fail and expects the
// second to finish.
func TestQueueFailureDoesNotBlock(t *testing.T) {
	d, g, m := queueSetup(t, "a", "b")
	delete(g.data, "https://models.example.com/r/a")
	g.release("a")
	g.release("b")
	start(t, d, "a", m["a"])
	start(t, d, "b", m["b"])
	until(t, "b ready", func() bool { return d.Status("b", modelOf(m["b"])).State == "ready" })
	if s := d.Status("a", modelOf(m["a"])); s.State != "error" || s.Error == "" {
		t.Fatalf("a: %+v", s)
	}
}

// TestQueueDuplicateAndBound ignores a repeated request and refuses more than
// MaxQueued waiting downloads.
func TestQueueDuplicateAndBound(t *testing.T) {
	names := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}
	d, _, m := queueSetup(t, names...)
	start(t, d, "p0", m["p0"])
	until(t, "p0 to run", func() bool { return d.Status("p0", modelOf(m["p0"])).State == "downloading" })
	start(t, d, "p0", m["p0"])
	start(t, d, "p1", m["p1"])
	start(t, d, "p1", m["p1"])
	if s := d.Status("p1", modelOf(m["p1"])); s.Position != 1 {
		t.Fatalf("duplicate changed the queue: %+v", s)
	}
	for _, id := range names[2:MaxQueued] {
		start(t, d, id, m[id])
	}
	if err := d.Start("p8", modelOf(m["p8"]), nil, []string{"models.example.com"}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("beyond the bound: %v", err)
	}
	if d.Active("p8") {
		t.Fatal("refused request must not be queued")
	}
}

// TestQueueCloseStopsWork closes with a running and a waiting download.
func TestQueueCloseStopsWork(t *testing.T) {
	d, _, m := queueSetup(t, "a", "b")
	start(t, d, "a", m["a"])
	start(t, d, "b", m["b"])
	until(t, "a to run", func() bool { return d.Status("a", modelOf(m["a"])).State == "downloading" })
	d.Close()
	if d.Active("a") || d.Active("b") {
		t.Fatal("work remained after Close")
	}
	if err := d.Start("a", modelOf(m["a"]), nil, []string{"models.example.com"}); err == nil {
		t.Fatal("a closed downloader accepted work")
	}
}
