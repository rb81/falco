// This file is the embedding service: it ties the settings, the model files and
// the engine together and runs the background worker that embeds queued
// chunks. The worker is restart-safe because the queue is the chunk table
// itself: a chunk is "pending" until its vector is stored, and the vector and
// the "done" mark are written in one transaction.
package embed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/content"
)

const (
	// batchSize is how many chunks are taken from the queue at once.
	batchSize = 8
	// pieceBytes is the size the built-in engine reads in one go. Long chunks are
	// split into pieces of about this size, because reading many short texts is
	// much cheaper than one long one (the cost of reading grows faster than the
	// length) and the engine can then run with a small window.
	pieceBytes = 1800
	// maxEmbedBytes is how much of one chunk the built-in engine embeds (two
	// pieces). Cost grows with the text read, so the cap keeps indexing quick;
	// the rest of a long chunk is still found by keyword search.
	maxEmbedBytes = 2 * pieceBytes
	// retryDelay is how long the worker waits after a transient failure.
	retryDelay = 10 * time.Second
	// pollDelay is how often an idle worker looks for new chunks.
	pollDelay = 5 * time.Second
	// rateWindow is how far back the speed figure looks.
	rateWindow = 2 * time.Minute
)

// Engine is what the service needs from the embedding engine. Server is the
// real one; tests use a stand-in.
type Engine interface {
	Embedder
	SetThreads(n int)
	SetModel(path, sha string)
	SetPooling(pooling string)
	State() (state, detail string)
	Stop()
}

// Service owns the embedding queue.
type Service struct {
	db      *sql.DB
	content *content.Store
	dir     string
	engine  Engine
	client  *http.Client // nil means the default download client
	// rtRoot is where the engine is installed; rtOverride is an operator's own binary.
	rtRoot, rtOverride string
	wake               chan struct{}
	dl                 downloads

	mu      sync.Mutex // guards the fields below
	lastErr string
	done    []time.Time        // when recent chunks finished, for the speed figure
	cancel  context.CancelFunc // stops the batch in flight, if any

	// prov reaches the inference module; tested is the last passed provider test.
	prov   Provider
	tested testedProvider
}

// interrupt cancels the batch being embedded right now, so a pause takes
// effect at once instead of after the batch. The chunks stay queued.
func (s *Service) interrupt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

// New returns a service. dir is the folder that holds model files.
func New(db *sql.DB, dir string, engine Engine) *Service {
	return &Service{db: db, content: content.New(db), dir: dir, engine: engine, wake: make(chan struct{}, 1)}
}

// wakeUp tells an idle worker to look for work now.
func (s *Service) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run is the worker loop. It returns when ctx ends and unloads the engine.
func (s *Service) Run(ctx context.Context) {
	defer s.engine.Stop()
	for ctx.Err() == nil {
		delay := pollDelay
		busy, err := s.step(ctx)
		switch {
		case err != nil:
			s.setErr(err)
			delay = retryDelay
		case busy:
			s.setErr(nil)
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-time.After(delay):
		}
	}
}

// setErr remembers the last problem for the status page.
func (s *Service) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastErr = ""
	if err != nil {
		s.lastErr = err.Error()
	}
}

// chunk is one queued chunk with the title of its item.
type chunk struct {
	id          int64
	title, text string
}

// step embeds one batch. It reports whether it did any work, so the loop can
// go straight on to the next batch. A returned error means a transient
// problem: the chunks stay queued and the loop waits before trying again.
func (s *Service) step(ctx context.Context) (bool, error) {
	st, err := readSettings(ctx, s.db)
	if err != nil {
		return false, err
	}
	if !st.Enabled || st.Paused {
		s.engine.Stop()
		return false, nil
	}
	act, err := s.activate(ctx, st)
	if err != nil {
		return false, err
	}
	threads := st.Threads
	if st.Reindexing {
		threads = st.ReindexThreads
	}
	act.prepare(threads)

	batch, err := s.claim(ctx)
	if err != nil {
		return false, err
	}
	if len(batch) == 0 {
		if st.Reindexing {
			_, err = s.db.ExecContext(ctx, `UPDATE embed_settings SET reindexing = 0 WHERE id = 1 AND generation = ?`, st.Generation)
		}
		return false, err
	}
	bctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	err = s.embedBatch(bctx, st, act, batch)
	s.mu.Lock()
	s.cancel = nil
	s.mu.Unlock()
	// A cancelled batch is a pause, not a failure; its chunks are still queued.
	interrupted := bctx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil && interrupted {
		return false, nil
	}
	return true, err
}

// claim reads the next pending chunks, newest first so recent content becomes
// searchable soonest. Chunks with no text worth embedding are marked skipped.
func (s *Service) claim(ctx context.Context) ([]chunk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, i.title, c.text FROM content_chunks c
		JOIN content_items i ON i.id = c.item_id WHERE c.embed_state = 'pending' ORDER BY c.id DESC LIMIT ?`, batchSize)
	if err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	var out []chunk
	var empty []int64
	for rows.Next() {
		var c chunk
		if err := rows.Scan(&c.id, &c.title, &c.text); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan queue: %w", err)
		}
		if strings.TrimSpace(c.text) == "" || !utf8.ValidString(c.text) {
			empty = append(empty, c.id)
			continue
		}
		out = append(out, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("iterate queue: %w", err)
	}
	for _, id := range empty {
		if err := s.mark(ctx, id, "skipped", "no text to embed"); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 && len(empty) > 0 {
		return s.claim(ctx)
	}
	return out, nil
}

// mark sets a chunk's state and reason.
func (s *Service) mark(ctx context.Context, id int64, state, reason string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE content_chunks SET embed_state = ?, embed_reason = ? WHERE id = ?`, state, reason, id); err != nil {
		return fmt.Errorf("mark chunk: %w", err)
	}
	return nil
}

// embedBatch embeds a batch and stores the vectors. If the engine rejects the
// batch, the chunks are tried one at a time so one bad chunk cannot block the
// rest; a chunk that is rejected alone is marked failed. Any other error is
// returned so the batch stays queued.
func (s *Service) embedBatch(ctx context.Context, st Settings, act *active, batch []chunk) error {
	var inputs []string
	var pieces []int // how many inputs each chunk contributed
	for _, c := range batch {
		parts := []string{c.text}
		if act.split {
			parts = splitPieces(c.text, pieceBytes, maxEmbedBytes)
		}
		for _, p := range parts {
			inputs = append(inputs, act.document(c.title, p))
		}
		pieces = append(pieces, len(parts))
	}
	vecs, err := act.emb.Embed(ctx, inputs)
	if errors.Is(err, ErrRejected) && len(batch) > 1 {
		for _, c := range batch {
			if err := s.embedBatch(ctx, st, act, []chunk{c}); err != nil {
				return err
			}
		}
		return nil
	}
	if errors.Is(err, ErrRejected) {
		return s.mark(ctx, batch[0].id, "failed", err.Error())
	}
	if err != nil {
		return err
	}
	if len(vecs) != len(inputs) {
		return fmt.Errorf("the embedder returned %d vectors for %d texts", len(vecs), len(inputs))
	}
	_, dims := st.Active()
	joined := make([][]float32, len(batch))
	at := 0
	for i, n := range pieces {
		joined[i] = joinPieces(vecs[at:at+n], dims)
		at += n
	}
	return s.store(ctx, st, batch, joined)
}

// store writes the vectors and marks the chunks done in one transaction. If
// the settings were cleared or changed since the batch was claimed (the
// generation moved), the batch is discarded: its vectors belong to the old
// settings.
func (s *Service) store(ctx context.Context, st Settings, batch []chunk, vecs [][]float32) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin store: %w", err)
	}
	defer tx.Rollback()
	now, err := readSettings(ctx, tx)
	if err != nil {
		return err
	}
	if now.Generation != st.Generation {
		return nil
	}
	tag, dims := st.Active()
	for i, c := range batch {
		v, err := fitVector(vecs[i], dims, st.UsesProvider())
		if err != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'failed', embed_reason = ? WHERE id = ?`, err.Error(), c.id); err != nil {
				return err
			}
			continue
		}
		// The chunk may have been replaced while it was embedded; then nothing
		// matches and the stale vector is not stored.
		res, err := tx.ExecContext(ctx, `UPDATE content_chunks SET embed_state = 'done', embed_reason = '' WHERE id = ? AND embed_state = 'pending'`, c.id)
		if err != nil {
			return fmt.Errorf("mark done: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO content_vectors(chunk_id, model, dims, vec) VALUES (?, ?, ?, ?)`,
			c.id, tag, dims, Pack(v)); err != nil {
			return fmt.Errorf("store vector: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit vectors: %w", err)
	}
	s.recordDone(len(batch))
	return nil
}

// recordDone notes finished chunks for the speed figure.
func (s *Service) recordDone(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for range n {
		s.done = append(s.done, now)
	}
	cut := 0
	for cut < len(s.done) && now.Sub(s.done[cut]) > rateWindow {
		cut++
	}
	s.done = s.done[cut:]
}

// Status is everything the settings page shows.
type Status struct {
	Settings Settings
	Counts   Counts
	// Engine is "off", "starting", "ready" or "error"; Detail explains an error.
	Engine, Detail string
	ModelReady     bool
	// EngineReady is true when the engine binary is in place; EngineSupported
	// when this machine can have one (a prebuilt release or an operator binary).
	EngineReady, EngineSupported bool
	Download                     *Download
	// Rate is chunks per second over the last two minutes; ETASeconds is the
	// time left at that speed, or 0 when it cannot be told.
	Rate       float64
	ETASeconds int
	// LastError is the latest transient problem, such as a missing model file.
	LastError string
}

// Status gathers the settings, counts, engine state and progress.
func (s *Service) Status(ctx context.Context) (Status, error) {
	st, err := s.GetSettings(ctx)
	if err != nil {
		return Status{}, err
	}
	counts, err := s.Counts(ctx)
	if err != nil {
		return Status{}, err
	}
	out := Status{Settings: st, Counts: counts, Download: s.Downloading()}
	out.Engine, out.Detail = s.engine.State()
	out.EngineReady, out.EngineSupported = s.EngineReady(), s.EngineSupported()
	if m, ok := Lookup(st.Model); ok {
		out.ModelReady = s.FileState(m).Present
	}
	if st.UsesProvider() {
		out.ModelReady, out.EngineReady, out.EngineSupported = true, true, true
	}
	s.mu.Lock()
	out.LastError = s.lastErr
	if n := len(s.done); n > 1 {
		if span := s.done[n-1].Sub(s.done[0]).Seconds(); span > 0 {
			out.Rate = float64(n-1) / span
		}
	}
	s.mu.Unlock()
	if out.Rate > 0 && counts.Pending > 0 {
		out.ETASeconds = int(float64(counts.Pending) / out.Rate)
	}
	return out, nil
}

// active is what one pass of the worker or a search embeds with: the engine or
// the provider, and how texts are prepared for it.
type active struct {
	emb      Embedder
	provider bool
	// split is true for the built-in engine: long chunks are cut into pieces.
	split    bool
	document func(title, text string) string
	query    func(text string) string
	// prepare readies the built-in engine (threads, model file); a provider needs nothing.
	prepare func(threads int)
}

// activate picks the embedder for the saved settings, or says why it cannot
// run. For a provider this is where consent is enforced (see remoteEmbedder);
// for the local engine it checks the model file and the engine binary.
func (s *Service) activate(ctx context.Context, st Settings) (*active, error) {
	if st.UsesProvider() {
		p, err := s.providerEmbedder(st)
		if err != nil {
			return nil, err
		}
		s.engine.Stop()
		return &active{emb: p, provider: true, document: prepareProviderDocument, query: func(t string) string { return t }, prepare: func(int) {}}, nil
	}
	model, ok := Lookup(st.Model)
	if !ok {
		return nil, errors.New("the selected model is not known")
	}
	if !s.FileState(model).Present {
		return nil, errors.New("the model file is missing; download it or place it in the model folder")
	}
	if !s.EngineReady() {
		return nil, errors.New("the embedding engine is not installed; download it on the Search index page")
	}
	return &active{emb: s.engine, split: true,
		document: func(title, text string) string { return model.Prepare(Document, title, text) },
		query:    func(text string) string { return model.Prepare(Query, "", text) },
		prepare: func(threads int) {
			s.engine.SetThreads(threads)
			s.engine.SetModel(s.ModelPath(model), model.SHA256)
			s.engine.SetPooling(model.Pooling)
		}}, nil
}

// fitVector makes a vector ready to store. A vector from the built-in engine
// may be cut to a shorter size; a provider's vector must already have exactly
// the size the provider was tested with, so sizes are never mixed.
func fitVector(v []float32, dims int, provider bool) ([]float32, error) {
	if provider && len(v) != dims {
		return nil, fmt.Errorf("the provider returned %d numbers, expected %d", len(v), dims)
	}
	return Shorten(v, dims)
}

// splitPieces cuts text into pieces of at most size bytes, preferring to break
// at a blank line, then a line break, then a space, and never inside a
// character. Only the first limit bytes are used. Short text is one piece.
func splitPieces(text string, size, limit int) []string {
	text = cutUTF8(text, limit)
	var out []string
	for len(text) > size {
		cut := size
		window := text[:size]
		for _, sep := range []string{"\n\n", "\n", " "} {
			// Only break in the second half, so pieces are not tiny.
			if i := strings.LastIndex(window, sep); i >= size/2 {
				cut = i + len(sep)
				break
			}
		}
		for cut > 0 && text[cut]&0xC0 == 0x80 {
			cut--
		}
		if piece := strings.TrimSpace(text[:cut]); piece != "" {
			out = append(out, piece)
		}
		text = text[cut:]
	}
	if piece := strings.TrimSpace(text); piece != "" || len(out) == 0 {
		out = append(out, piece)
	}
	return out
}

// joinPieces makes one vector for a chunk from the vectors of its pieces: each
// is cut to dims and scaled to length one, then they are averaged and scaled
// again. One piece gives the same vector as before. A piece that cannot be cut
// (too short, or not a number) makes the whole chunk's vector unusable, which
// store reports as a failed chunk.
func joinPieces(vecs [][]float32, dims int) []float32 {
	if len(vecs) == 1 {
		return vecs[0]
	}
	sum := make([]float32, dims)
	for _, v := range vecs {
		n, err := Shorten(v, dims)
		if err != nil {
			return v
		}
		for i, x := range n {
			sum[i] += x
		}
	}
	return sum
}
