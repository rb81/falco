// This file is the download manager for voice model files: the queue, the
// per-model status and cancelling. Requests run strictly one after another in
// the order they arrive. One at a time is deliberate: model files are large,
// parallel downloads would fight for the same bandwidth (each finishing later,
// none usable sooner) and hold several partial files and hash states at once.
// The queue is short, lives in memory only and is empty after a restart; what
// is on disk is not lost, because a restarted request resumes from the partial
// file. A failed or cancelled download never blocks the ones behind it. The
// file-by-file fetching lives in download_file.go.
package voice

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"falco/internal/pluginmeta"
)

// MaxQueued is the most downloads that can wait, the running one included.
const MaxQueued = 8

var (
	// ErrBusy means a model's files cannot change now because it is queued or downloading.
	ErrBusy = errors.New("voice: the model is queued or downloading")
	// ErrQueueFull means too many downloads are already waiting.
	ErrQueueFull = errors.New("voice: the download queue is full")
	// ErrNotQueued means the model has no queued or running download to cancel.
	ErrNotQueued = errors.New("voice: the model is not queued or downloading")
	// ErrNotApproved means the user has not approved the download host.
	ErrNotApproved = errors.New("voice: the download host was not approved")
)

// Status describes the download state of one plugin's files.
type Status struct {
	// State is none, partial, ready, queued, downloading or error.
	State string `json:"state"`
	// Done and Total are bytes; Files and FilesDone count pinned files.
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
	Files     int    `json:"files"`
	FilesDone int    `json:"files_done"`
	Error     string `json:"error,omitempty"`
	// Position is the place in the queue (1 is next to run) while queued.
	Position int `json:"position,omitempty"`
	// File is the pinned file being fetched and Speed the bytes per second
	// of this run, both only while downloading.
	File  string `json:"file,omitempty"`
	Speed int64  `json:"speed,omitempty"`
}

// Downloader fetches pinned files into a Files cache.
type Downloader struct {
	files   *Files
	fetch   Fetcher
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	current *job
	queue   []*job
	working bool
	last    map[string]Status
}

// job is one requested download: waiting, running or just finished.
type job struct {
	plugin string
	model  Model
	ts     []target
	status Status
	// finished counts bytes of completed files, cur of the file in progress.
	finished, cur int64
	// ctx stops this job alone; canceled records that the user asked for it.
	ctx      context.Context
	stop     context.CancelFunc
	canceled bool
	// fetched counts bytes received in this run, since started, for the speed.
	fetched int64
	started time.Time
}

// NewDownloader creates a manager. Close stops the running download and drops
// the queue.
func NewDownloader(files *Files, fetch Fetcher) *Downloader {
	ctx, cancel := context.WithCancel(context.Background())
	return &Downloader{files: files, fetch: fetch, ctx: ctx, cancel: cancel, last: map[string]Status{}}
}

// Close cancels the running download, forgets the queue and waits for the
// worker to stop. Partial files stay on disk for the next resume.
func (d *Downloader) Close() {
	d.mu.Lock()
	d.queue = nil
	d.mu.Unlock()
	d.cancel()
	d.wg.Wait()
}

// Status reports the state for one model: running, queued, the last failure
// or what is on disk.
func (d *Downloader) Status(pluginID string, m Model) Status {
	key := m.key(pluginID)
	d.mu.Lock()
	if j := d.current; j != nil && j.model.key(j.plugin) == key {
		s := j.status
		s.Speed = j.speed()
		d.mu.Unlock()
		return s
	}
	last, hadLast := d.last[key]
	position := 0
	for i, j := range d.queue {
		if j.model.key(j.plugin) == key {
			position = i + 1
		}
	}
	d.mu.Unlock()
	have, bytes := d.files.Present(pluginID, m)
	pinned := Pinned(m.Sources)
	s := Status{State: "none", Done: bytes, Total: totalSize(m.Sources), Files: len(pinned), FilesDone: have}
	switch {
	case have == len(pinned) && have > 0:
		s.State = "ready"
	case have > 0:
		s.State = "partial"
	}
	if position > 0 {
		s.State, s.Position = "queued", position
	} else if hadLast && last.State == "error" && s.State != "ready" {
		s.State, s.Error = "error", last.Error
	}
	return s
}

// speed is the bytes per second received in this run; the caller holds d.mu.
func (j *job) speed() int64 {
	secs := time.Since(j.started).Seconds()
	if secs < 1 || j.fetched == 0 {
		return 0
	}
	return int64(float64(j.fetched) / secs)
}

// totalSize adds up the pinned sizes.
func totalSize(sources []pluginmeta.VoiceSource) int64 {
	var n int64
	for _, f := range Pinned(sources) {
		n += f.Size
	}
	return n
}

// Start queues a model's files for download. approved must list exactly the
// hosts and redirect-host patterns the download will contact (see Hosts). A
// model that is already queued or running is left as it is and the call
// succeeds, so a repeated click is harmless. It returns ErrQueueFull when
// MaxQueued downloads are already waiting.
func (d *Downloader) Start(pluginID string, m Model, overrides map[string]string, approved []string) error {
	ts, err := targets(pluginID, m, overrides)
	if err != nil {
		return err
	}
	hosts, _ := Hosts(pluginID, m, overrides)
	got := make([]string, 0, len(approved))
	for _, a := range approved {
		got = append(got, strings.ToLower(a))
	}
	sort.Strings(got)
	if !slices.Equal(got, hosts) {
		return ErrNotApproved
	}
	key := m.key(pluginID)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctx.Err() != nil {
		return ErrBusy
	}
	if d.queuedLocked(key) {
		return nil
	}
	if n := len(d.queue); d.current != nil && n+1 >= MaxQueued || n >= MaxQueued {
		return ErrQueueFull
	}
	ctx, stop := context.WithCancel(d.ctx)
	d.queue = append(d.queue, &job{plugin: pluginID, model: m, ts: ts, ctx: ctx, stop: stop,
		status: Status{State: "downloading", Total: totalSize(m.Sources), Files: len(Pinned(m.Sources))}})
	delete(d.last, key)
	if !d.working {
		d.working = true
		d.wg.Add(1)
		go d.work()
	}
	return nil
}

// queuedLocked reports whether a model is running or waiting; d.mu is held.
func (d *Downloader) queuedLocked(key string) bool {
	if d.current != nil && d.current.model.key(d.current.plugin) == key {
		return true
	}
	return slices.ContainsFunc(d.queue, func(j *job) bool { return j.model.key(j.plugin) == key })
}

// Active reports whether a model is running or waiting in the queue. The key
// is the model's queue key (see Model.key).
func (d *Downloader) Active(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queuedLocked(key)
}

// Cancel removes a waiting download from the queue, or stops the running one.
// A stopped download keeps its partial file, so asking again resumes it; the
// delete button removes the files for good. It returns ErrNotQueued when the
// model has neither. The key is the model's queue key (see Model.key).
func (d *Downloader) Cancel(key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, j := range d.queue {
		if j.model.key(j.plugin) == key {
			d.queue = slices.Delete(d.queue, i, i+1)
			j.stop()
			return nil
		}
	}
	if j := d.current; j != nil && j.model.key(j.plugin) == key {
		j.canceled = true
		j.stop()
		return nil
	}
	return ErrNotQueued
}

// work runs queued downloads one after another until the queue is empty. A
// failed or cancelled job only ends itself; the next one still runs.
func (d *Downloader) work() {
	defer d.wg.Done()
	for {
		d.mu.Lock()
		if len(d.queue) == 0 || d.ctx.Err() != nil {
			d.working = false
			d.mu.Unlock()
			return
		}
		j := d.queue[0]
		d.queue = d.queue[1:]
		j.started = time.Now()
		d.current = j
		d.mu.Unlock()

		err := d.run(j)
		j.stop()

		d.mu.Lock()
		switch {
		case j.canceled || d.ctx.Err() != nil:
		case err != nil:
			j.status.State, j.status.Error = "error", boundedDetail(err.Error())
			d.last[j.model.key(j.plugin)] = j.status
		default:
			j.status.State = "ready"
			d.files.pruneOldVersions(j.plugin, j.model)
		}
		d.current = nil
		d.mu.Unlock()
	}
}
