// This file is the download manager for voice model files. One download runs
// at a time. Each pinned file is fetched from the plugin's source (or the
// user's override), counted against its pinned size, hashed while it is
// written and only moved into place when size and SHA-256 both match. An
// interrupted download keeps its partial file and resumes from it; a file
// that is too big or has the wrong hash is thrown away. The user approves the
// download host explicitly, the same rule other outbound requests follow.
package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"falco/internal/pluginmeta"
)

var (
	// ErrBusy means another download is already running.
	ErrBusy = errors.New("voice: a download is already running")
	// ErrNotApproved means the user has not approved the download host.
	ErrNotApproved = errors.New("voice: the download host was not approved")
)

// Status describes the download state of one plugin's files.
type Status struct {
	// State is none, partial, ready, downloading or error.
	State string `json:"state"`
	// Done and Total are bytes; Files and FilesDone count pinned files.
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
	Files     int    `json:"files"`
	FilesDone int    `json:"files_done"`
	Error     string `json:"error,omitempty"`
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
	last    map[string]Status
}

// job is the running (or last finished) download.
type job struct {
	plugin string
	status Status
	// finished counts bytes of completed files, cur of the file in progress.
	finished, cur int64
}

// NewDownloader creates a manager. Close stops a running download.
func NewDownloader(files *Files, fetch Fetcher) *Downloader {
	ctx, cancel := context.WithCancel(context.Background())
	return &Downloader{files: files, fetch: fetch, ctx: ctx, cancel: cancel, last: map[string]Status{}}
}

// Close cancels a running download and waits for it to stop. Partial files
// stay on disk for the next resume.
func (d *Downloader) Close() {
	d.cancel()
	d.wg.Wait()
}

// target is one pinned file with the place it is fetched from.
type target struct {
	pin       pluginmeta.VoiceFile
	base      *url.URL
	redirects []string
}

// targets pairs every pinned file with its source's base URL. overrides maps a
// source id to a replacement base URL; an override drops that source's
// redirect hosts, so a replaced source never follows redirects it did not
// declare itself.
func targets(v *pluginmeta.Voice, overrides map[string]string) ([]target, error) {
	var out []target
	for _, src := range v.Sources {
		raw, redirects := src.BaseURL, src.RedirectHosts
		if o := overrides[src.ID]; o != "" {
			raw, redirects = o, nil
		}
		base, err := ParseBase(raw)
		if err != nil {
			return nil, fmt.Errorf("source %s: %w", src.ID, err)
		}
		for _, f := range src.Files {
			out = append(out, target{f, base, redirects})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("voice: the plugin has no files to download")
	}
	return out, nil
}

// Hosts returns the distinct host[:port] values a download would contact,
// sorted, using any overrides. The settings page shows them for approval.
func Hosts(v *pluginmeta.Voice, overrides map[string]string) ([]string, error) {
	ts, err := targets(v, overrides)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var hosts []string
	for _, t := range ts {
		if h := strings.ToLower(t.base.Host); !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

// Status reports the state for one plugin: the running job, the last failure
// or what is on disk.
func (d *Downloader) Status(pluginID string, v *pluginmeta.Voice) Status {
	d.mu.Lock()
	if d.current != nil && d.current.plugin == pluginID {
		s := d.current.status
		d.mu.Unlock()
		return s
	}
	last, hadLast := d.last[pluginID]
	d.mu.Unlock()
	have, bytes := d.files.Present(pluginID, v)
	s := Status{State: "none", Done: bytes, Total: totalSize(v), Files: len(Pinned(v)), FilesDone: have}
	switch {
	case have == len(Pinned(v)) && have > 0:
		s.State = "ready"
	case have > 0:
		s.State = "partial"
	}
	if hadLast && last.State == "error" && s.State != "ready" {
		s.State, s.Error = "error", last.Error
	}
	return s
}

// totalSize adds up the pinned sizes.
func totalSize(v *pluginmeta.Voice) int64 {
	var n int64
	for _, f := range Pinned(v) {
		n += f.Size
	}
	return n
}

// Start begins downloading a plugin's files in the background. approved must
// list exactly the hosts the download will contact.
func (d *Downloader) Start(pluginID string, v *pluginmeta.Voice, overrides map[string]string, approved []string) error {
	ts, err := targets(v, overrides)
	if err != nil {
		return err
	}
	hosts, _ := Hosts(v, overrides)
	got := make([]string, 0, len(approved))
	for _, a := range approved {
		got = append(got, strings.ToLower(a))
	}
	sort.Strings(got)
	if !slices.Equal(got, hosts) {
		return ErrNotApproved
	}
	d.mu.Lock()
	if d.current != nil || d.ctx.Err() != nil {
		d.mu.Unlock()
		return ErrBusy
	}
	j := &job{plugin: pluginID, status: Status{State: "downloading", Total: totalSize(v), Files: len(Pinned(v))}}
	d.current = j
	d.mu.Unlock()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := d.run(j, pluginID, v, ts)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			j.status.State, j.status.Error = "error", boundedDetail(err.Error())
		} else {
			j.status.State = "ready"
			d.files.pruneOldVersions(pluginID, v.Version)
		}
		d.last[pluginID] = j.status
		d.current = nil
	}()
	return nil
}

// boundedDetail makes a short one-line message safe to show.
func boundedDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = Truncate(s, 200) + "..."
	}
	return s
}

// run downloads every pinned file in order, each from its own source.
func (d *Downloader) run(j *job, pluginID string, v *pluginmeta.Voice, ts []target) error {
	for _, t := range ts {
		pin := t.pin
		dest, _, err := d.files.path(pluginID, v, pin.Path)
		if err != nil {
			return err
		}
		if err := d.one(j, dest, pin, t.base, t.redirects); err != nil {
			return fmt.Errorf("%s: %w", pin.Path, err)
		}
		d.mu.Lock()
		j.status.FilesDone++
		d.mu.Unlock()
	}
	return nil
}

// one fetches a single pinned file, resuming a partial file when it can.
func (d *Downloader) one(j *job, dest string, pin pluginmeta.VoiceFile, base *url.URL, redirects []string) error {
	if f, err := os.Open(dest); err == nil {
		ok := verifyReader(f, pin) == nil
		f.Close()
		if ok {
			d.finish(j, pin.Size)
			return nil
		}
		_ = os.Remove(dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("prepare cache folder: %w", err)
	}
	part := dest + ".part"
	h := sha256.New()
	have, err := hashExisting(part, h, pin.Size)
	if err != nil {
		return err
	}
	u := base.JoinPath(path.Clean(pin.Path))
	resp, err := d.fetch.Fetch(d.ctx, u.String(), have, pin.Size+1, redirects)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.Status == http.StatusOK:
		have = 0
		h.Reset()
	case resp.Status == http.StatusPartialContent && resp.Start == have:
	default:
		return fmt.Errorf("the server answered %d", resp.Status)
	}
	flags := os.O_WRONLY | os.O_CREATE
	if have == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return fmt.Errorf("write cache file: %w", err)
	}
	d.setCur(j, have)
	n, copyErr := io.Copy(io.MultiWriter(f, h, progressWriter{d, j}), io.LimitReader(resp.Body, pin.Size-have+1))
	if err := f.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	total := have + n
	switch {
	case total > pin.Size:
		_ = os.Remove(part)
		return errors.New("the file is larger than its pinned size")
	case copyErr != nil || total < pin.Size:
		return errors.New("the connection ended early; the download can be resumed")
	case hex.EncodeToString(h.Sum(nil)) != pin.SHA256:
		_ = os.Remove(part)
		return errors.New("the file does not match its pinned SHA-256")
	}
	if err := os.Rename(part, dest); err != nil {
		return fmt.Errorf("finish cache file: %w", err)
	}
	d.finish(j, pin.Size)
	return nil
}

// setCur sets the bytes of the file in progress.
func (d *Downloader) setCur(j *job, n int64) {
	d.mu.Lock()
	j.cur = n
	j.status.Done = j.finished + j.cur
	d.mu.Unlock()
}

// finish moves a completed file's bytes into the finished count.
func (d *Downloader) finish(j *job, size int64) {
	d.mu.Lock()
	j.finished += size
	j.cur = 0
	j.status.Done = j.finished
	d.mu.Unlock()
}

// progressWriter counts written bytes into the job as they arrive.
type progressWriter struct {
	d *Downloader
	j *job
}

// Write counts len(p) bytes.
func (w progressWriter) Write(p []byte) (int, error) {
	w.d.mu.Lock()
	w.j.cur += int64(len(p))
	w.j.status.Done = w.j.finished + w.j.cur
	w.d.mu.Unlock()
	return len(p), nil
}

// hashExisting feeds an existing partial file into h and returns its size. A
// partial file larger than expected is discarded.
func hashExisting(part string, h io.Writer, max int64) (int64, error) {
	f, err := os.Open(part)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.Copy(h, io.LimitReader(f, max+1))
	if err != nil || n > max {
		_ = os.Remove(part)
		return 0, errors.New("discarded an unusable partial file; try again")
	}
	return n, nil
}
