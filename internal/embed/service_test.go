// This file tests the queue, the settings and the model download with a
// stand-in engine, so no model or llama-server is needed.
package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"falco/internal/content"
	"falco/internal/storage"
)

// stubEngine embeds without a model: the first value of every vector is the
// text length and the rest are constant, so vectors can be checked by eye.
type stubEngine struct {
	mu       sync.Mutex
	calls    int
	threads  int
	fail     error
	onEmbed  func()
	rejected string
	// topics, when set, makes vectors from topic words: a text gets weight on
	// the dimension of every topic word it contains, so related texts match.
	topics  map[string]int
	stopped bool
}

// Embed answers one vector of 768 values per input.
func (e *stubEngine) Embed(ctx context.Context, in []string) ([][]float32, error) {
	e.mu.Lock()
	e.calls++
	fail, hook := e.fail, e.onEmbed
	e.mu.Unlock()
	if hook != nil {
		hook()
	}
	if fail != nil {
		return nil, fail
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]float32, len(in))
	for i, text := range in {
		if e.rejected != "" && strings.Contains(text, e.rejected) {
			return nil, ErrRejected
		}
		v := make([]float32, 768)
		if e.topics != nil {
			for word, dim := range e.topics {
				if strings.Contains(strings.ToLower(text), word) {
					v[dim] = 1
				}
			}
			v[767] = 0.01
			out[i] = v
			continue
		}
		for j := range v {
			v[j] = 0.1
		}
		v[0] = float32(len(text))
		out[i] = v
	}
	return out, nil
}

func (e *stubEngine) SetThreads(n int)          { e.mu.Lock(); e.threads = n; e.mu.Unlock() }
func (e *stubEngine) SetModel(path, sha string) {}
func (e *stubEngine) SetPooling(string)         {}
func (e *stubEngine) State() (string, string)   { return "ready", "" }
func (e *stubEngine) Stop()                     { e.mu.Lock(); e.stopped = true; e.mu.Unlock() }

// fixture opens a migrated database, a content store, a service with a sparse
// model file of the pinned size, and the stand-in engine.
func fixture(t *testing.T) (*Service, *content.Store, *stubEngine) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dir := t.TempDir()
	// Every catalogue model has a sparse file of its pinned size.
	for _, m := range Models() {
		f, err := os.Create(filepath.Join(dir, m.File))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(m.Bytes); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	eng := &stubEngine{}
	return New(db, dir, eng), content.New(db), eng
}

// drain runs the worker step until no work is left.
func drain(t *testing.T, s *Service) {
	t.Helper()
	for range 100 {
		busy, err := s.step(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !busy {
			return
		}
	}
	t.Fatal("queue did not drain")
}

// TestQueueEmbedsPendingChunks checks the whole path: saved text becomes
// vectors of the configured size, scaled to length one, and chunks are marked.
func TestQueueEmbedsPendingChunks(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a", Title: "T"}, "first note"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "b"}, "   "); err != nil {
		t.Fatal(err)
	}
	// A model with another size starts a re-index, which uses the higher thread count.
	if _, err := s.Configure(ctx, Update{Model: ptr("granite-embedding-english-r2-q8")}); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	c, err := s.Counts(ctx)
	if err != nil || c.Total != 2 || c.Done != 1 || c.Skipped != 1 || c.Pending != 0 {
		t.Fatalf("counts %+v, %v", c, err)
	}
	var blob []byte
	var model string
	var dims int
	if err := s.db.QueryRow(`SELECT model, dims, vec FROM content_vectors`).Scan(&model, &dims, &blob); err != nil {
		t.Fatal(err)
	}
	v, _ := Unpack(blob)
	if model != "granite-embedding-english-r2-q8" || dims != 768 || len(v) != 768 || Dot(v, v) < 0.999 || Dot(v, v) > 1.001 {
		t.Fatalf("stored vector: %s %d %d %v", model, dims, len(v), Dot(v, v))
	}
	// The size change above started a re-index, which uses the higher count.
	if eng.threads != 4 {
		t.Fatalf("threads %d", eng.threads)
	}
	// Deleting the item removes its vector with it.
	if err := store.Delete(ctx, "note", "a"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("vectors left: %d, %v", n, err)
	}
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }

// TestStatusByKindCounts checks that Status also breaks the chunk counts down
// by content kind, so every embedding source (including the bundled help
// center) is visible, while Counts stays the aggregate over all chunks.
func TestStatusByKindCounts(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	// Two help items, one library item and one mail item, each with one chunk.
	if _, err := store.SaveBundled(ctx, content.Item{Kind: "help", Ref: "h1", Title: "Help one"}, "help text one"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveBundled(ctx, content.Item{Kind: "help", Ref: "h2", Title: "Help two"}, "help text two"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, content.Item{Kind: "library", Ref: "l1", Title: "Lib"}, "library text"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, content.Item{Kind: "mail", Ref: "m1", Title: "Mail"}, "mail text"); err != nil {
		t.Fatal(err)
	}
	// Mix the states: one help chunk done, the other skipped, library pending, mail failed.
	if _, err := s.db.Exec(`UPDATE content_chunks SET embed_state = 'done'
		WHERE item_id = (SELECT id FROM content_items WHERE kind = 'help' AND ref = 'h1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE content_chunks SET embed_state = 'skipped', embed_reason = 'no text to embed'
		WHERE item_id = (SELECT id FROM content_items WHERE kind = 'help' AND ref = 'h2')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE content_chunks SET embed_state = 'failed', embed_reason = 'too long'
		WHERE item_id = (SELECT id FROM content_items WHERE kind = 'mail')`); err != nil {
		t.Fatal(err)
	}
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Counts.Total != 4 || st.Counts.Done != 1 || st.Counts.Pending != 1 || st.Counts.Skipped != 1 || st.Counts.Failed != 1 {
		t.Fatalf("aggregate counts changed: %+v", st.Counts)
	}
	want := map[string]KindCounts{
		"help":    {Total: 2, Done: 1, Pending: 0, Skipped: 1, Failed: 0},
		"library": {Total: 1, Done: 0, Pending: 1, Skipped: 0, Failed: 0},
		"mail":    {Total: 1, Done: 0, Pending: 0, Skipped: 0, Failed: 1},
	}
	if len(st.ByKind) != len(want) {
		t.Fatalf("by-kind %v, want kinds %v", st.ByKind, want)
	}
	for kind, w := range want {
		if got := st.ByKind[kind]; got != w {
			t.Fatalf("kind %q: got %+v, want %+v", kind, got, w)
		}
	}
}

// TestRejectedChunkFailsAlone checks that one bad chunk is marked failed and
// the others in its batch still succeed.
func TestRejectedChunkFailsAlone(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	eng.rejected = "BAD"
	for _, r := range []string{"a", "b", "c"} {
		text := "fine " + r
		if r == "b" {
			text = "BAD " + r
		}
		if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: r}, text); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, s)
	c, _ := s.Counts(ctx)
	if c.Done != 2 || c.Failed != 1 {
		t.Fatalf("counts %+v", c)
	}
	reasons, err := s.FailureReasons(ctx)
	if err != nil || len(reasons) != 1 {
		t.Fatalf("reasons %v, %v", reasons, err)
	}
	if err := s.RetryFailed(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Counts(ctx); c.Pending != 1 || c.Failed != 0 {
		t.Fatalf("after retry %+v", c)
	}
}

// TestTransientFailureKeepsQueue checks that an engine failure leaves the chunks
// queued and reports the error instead of marking anything failed.
func TestTransientFailureKeepsQueue(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	eng.fail = errors.New("engine down")
	if _, err := s.step(ctx); err == nil {
		t.Fatal("no error")
	}
	if c, _ := s.Counts(ctx); c.Pending != 1 || c.Failed != 0 {
		t.Fatalf("counts %+v", c)
	}
	eng.fail = nil
	drain(t, s)
	if c, _ := s.Counts(ctx); c.Done != 1 {
		t.Fatalf("counts %+v", c)
	}
}

// TestChangeDuringBatchIsDiscarded checks that a batch embedded under old
// settings is not stored after the vectors were cleared.
func TestChangeDuringBatchIsDiscarded(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	eng.onEmbed = func() { _ = s.Clear(ctx) }
	if _, err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale vector stored: %d, %v", n, err)
	}
	if c, _ := s.Counts(ctx); c.Pending != 1 {
		t.Fatalf("counts %+v", c)
	}
}

// TestPauseStopsWorkAndResumes checks that pausing cancels the batch in flight
// without an error, keeps the chunks queued, idles the worker, and that
// resuming finishes the work.
func TestPauseStopsWorkAndResumes(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	eng.onEmbed = func() { _, _ = s.Configure(ctx, Update{Paused: ptr(true)}) }
	if busy, err := s.step(ctx); err != nil || busy {
		t.Fatalf("cancelled batch: busy %v, err %v", busy, err)
	}
	eng.onEmbed = nil
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("vector stored while paused: %d, %v", n, err)
	}
	calls := eng.calls
	if busy, err := s.step(ctx); err != nil || busy || eng.calls != calls || !eng.stopped {
		t.Fatalf("paused step did work: busy %v, err %v, calls %d", busy, err, eng.calls)
	}
	if _, err := s.Configure(ctx, Update{Paused: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	if c, _ := s.Counts(ctx); c.Done != 1 || c.Pending != 0 {
		t.Fatalf("counts %+v", c)
	}
}

// TestSettingsRules checks validation, the rebuild on a size change, no rebuild
// for a thread change, the higher thread count while re-indexing, and Clear.
func TestSettingsRules(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	for _, bad := range []Update{{Model: ptr("nope")}, {Dims: ptr(100)}, {Dims: ptr(256)}, {Threads: ptr(0)}, {ReindexThreads: ptr(99)}} {
		if _, err := s.Configure(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v accepted: %v", bad, err)
		}
	}
	start, _ := s.GetSettings(ctx)
	st, err := s.Configure(ctx, Update{Threads: ptr(3)})
	if err != nil || st.Reindexing || st.Generation != start.Generation {
		t.Fatalf("thread change: %+v, %v", st, err)
	}
	if c, _ := s.Counts(ctx); c.Done != 1 {
		t.Fatalf("thread change cleared vectors: %+v", c)
	}
	st, err = s.Configure(ctx, Update{Model: ptr("granite-embedding-small-english-r2-q8")})
	if err != nil || !st.Reindexing || st.Generation != start.Generation+1 {
		t.Fatalf("size change: %+v, %v", st, err)
	}
	if c, _ := s.Counts(ctx); c.Pending != 1 || c.Done != 0 {
		t.Fatalf("size change did not queue: %+v", c)
	}
	if busy, err := s.step(ctx); err != nil || !busy || eng.threads != 4 {
		t.Fatalf("re-index threads %d, %v, %v", eng.threads, busy, err)
	}
	drain(t, s)
	if st, _ := s.GetSettings(ctx); st.Reindexing {
		t.Fatal("re-index flag not cleared when the queue emptied")
	}
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ = s.GetSettings(ctx)
	if !st.Enabled || st.Generation != start.Generation+2 || !st.Reindexing {
		t.Fatalf("after clear: %+v", st)
	}
	if busy, err := s.step(ctx); err != nil || !busy {
		t.Fatalf("clear must restart indexing: %v, %v", busy, err)
	}
}

// TestClearResumesPausedIndex checks that Clear on a paused index deletes the
// vectors and starts the work again.
func TestClearResumesPausedIndex(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	if _, err := s.Configure(ctx, Update{Paused: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetSettings(ctx); st.Paused {
		t.Fatal("still paused after clear")
	}
	drain(t, s)
	if c, _ := s.Counts(ctx); c.Done != 1 {
		t.Fatalf("counts %+v", c)
	}
}

// TestMissingModelWaits checks that a missing model file is reported and the
// worker does not touch the engine.
func TestMissingModelWaits(t *testing.T) {
	ctx := context.Background()
	s, store, eng := fixture(t)
	if _, err := store.Save(ctx, content.Item{Kind: "note", Ref: "a"}, "text"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.dir, "granite-embedding-97m-multilingual-r2-Q8_0.gguf")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.step(ctx); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("got %v", err)
	}
	if eng.calls != 0 {
		t.Fatal("engine was used without a model")
	}
	st, err := s.Status(ctx)
	if err != nil || st.ModelReady || st.Counts.Pending != 1 {
		t.Fatalf("status %+v, %v", st, err)
	}
}

// TestDownloadChecksHash checks that a download is installed only when its size
// and hash match, and that a mismatch leaves no file behind.
func TestDownloadChecksHash(t *testing.T) {
	body := []byte("pretend model weights")
	sum := sha256.Sum256(body)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	s, _, _ := fixture(t)
	s.client = srv.Client()
	good := Model{ID: "t", File: "t.gguf", URL: srv.URL, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(body))}
	s.dl.cur = &Download{}
	if err := s.fetch(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(s.ModelPath(good)); err != nil || string(got) != string(body) {
		t.Fatalf("installed file: %q, %v", got, err)
	}
	bad := good
	bad.File, bad.SHA256 = "bad.gguf", strings.Repeat("0", 64)
	if err := s.fetch(context.Background(), bad); err == nil {
		t.Fatal("a file with the wrong hash was installed")
	}
	if _, err := os.Stat(s.ModelPath(bad)); err == nil {
		t.Fatal("bad file left on disk")
	}
	if entries, _ := os.ReadDir(s.dir); len(entries) != len(Models())+1 { // the fixture files plus the good download
		t.Fatalf("leftover files: %v", entries)
	}
	plain := good
	plain.File, plain.URL = "plain.gguf", strings.Replace(srv.URL, "https", "http", 1)
	if err := s.fetch(context.Background(), plain); err == nil {
		t.Fatal("plain http accepted")
	}
}
