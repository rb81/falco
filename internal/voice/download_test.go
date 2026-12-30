// This file tests the on-disk cache and the download manager with a fake
// network: pinned paths only, size cap, hash mismatch, resume, failures and
// the host approval rule, plus the egress client's redirect rules.
package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/httpegress"
	"falco/internal/pluginmeta"
)

// fakeNet serves bytes by URL, honours offsets and can cut a download short.
type fakeNet struct {
	mu     sync.Mutex
	data   map[string][]byte
	cutAt  int64
	noResu bool
	calls  []int64
}

// Fetch returns the stored bytes from offset on.
func (n *fakeNet) Fetch(_ context.Context, rawURL string, offset, _ int64, _ []string) (*FetchResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, offset)
	b, ok := n.data[rawURL]
	if !ok {
		return &FetchResponse{Status: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	resp := &FetchResponse{Status: 200}
	if offset > 0 && !n.noResu {
		resp.Status, resp.Start, b = 206, offset, b[offset:]
	}
	if n.cutAt > 0 && int64(len(b)) > n.cutAt {
		resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(string(b[:n.cutAt])), errReader{}))
		n.cutAt = 0
		return resp, nil
	}
	resp.Body = io.NopCloser(strings.NewReader(string(b)))
	return resp, nil
}

// errReader fails after the data before it is read.
type errReader struct{}

// Read always fails.
func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

// voiceFor builds metadata pinning the given files.
func voiceFor(files map[string][]byte) *pluginmeta.Voice {
	v := &pluginmeta.Voice{Kind: "tts", Version: "1.0.0", Sources: []pluginmeta.VoiceSource{{ID: "main", BaseURL: "https://models.example.com/r/"}}}
	for name, b := range files {
		sum := sha256.Sum256(b)
		v.Sources[0].Files = append(v.Sources[0].Files, pluginmeta.VoiceFile{Path: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
	}
	return v
}

// modelOf returns the flat model of test metadata.
func modelOf(v *pluginmeta.Voice) Model {
	m, _ := ModelFor(v, "")
	return m
}

// wait polls until the downloader is idle and returns the plugin's status.
func wait(t *testing.T, d *Downloader, v *pluginmeta.Voice) Status {
	t.Helper()
	for i := 0; i < 500; i++ {
		if s := d.Status("p", modelOf(v)); s.State != "downloading" && s.State != "queued" {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("download did not finish")
	return Status{}
}

// TestDownloadVerifiesAndServes downloads two files and opens them.
func TestDownloadVerifiesAndServes(t *testing.T) {
	data := map[string][]byte{"a/model.bin": []byte(strings.Repeat("x", 5000)), "cfg.json": []byte("{}")}
	net := &fakeNet{data: map[string][]byte{}}
	for k, v := range data {
		net.data["https://models.example.com/r/"+k] = v
	}
	meta := voiceFor(data)
	files := NewFiles(t.TempDir())
	d := NewDownloader(files, net)
	defer d.Close()
	if err := d.Start("p", modelOf(meta), nil, []string{"other.example.com"}); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("unapproved host: %v", err)
	}
	if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); err != nil {
		t.Fatal(err)
	}
	s := wait(t, d, meta)
	if s.State != "ready" || s.Done != s.Total || s.FilesDone != 2 {
		t.Fatalf("status %+v", s)
	}
	f, _, err := files.Open("p", modelOf(meta), "a/model.bin")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, bad := range []string{"../a/model.bin", "/etc/passwd", "a/../cfg.json", "missing", ""} {
		if _, _, err := files.Open("p", modelOf(meta), bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if _, _, err := files.Open("../p", modelOf(meta), "cfg.json"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plugin id traversal: %v", err)
	}
}

// TestDownloadRejectsBadFiles covers a hash mismatch, an oversized file, a
// missing file and the override's host rule.
func TestDownloadRejectsBadFiles(t *testing.T) {
	good := []byte("hello world")
	meta := voiceFor(map[string][]byte{"f.bin": good})
	for name, served := range map[string][]byte{
		"hash":      []byte("hellp world"),
		"too big":   []byte("hello world and more"),
		"too small": []byte("hello"),
	} {
		t.Run(name, func(t *testing.T) {
			net := &fakeNet{data: map[string][]byte{"https://mirror.example.org/m/f.bin": served}}
			files := NewFiles(t.TempDir())
			d := NewDownloader(files, net)
			defer d.Close()
			if err := d.Start("p", modelOf(meta), map[string]string{"p/main": "https://mirror.example.org/m"}, []string{"mirror.example.org"}); err != nil {
				t.Fatal(err)
			}
			s := wait(t, d, meta)
			if s.State != "error" || s.Error == "" {
				t.Fatalf("status %+v", s)
			}
			if _, _, err := files.Open("p", modelOf(meta), "f.bin"); err == nil {
				t.Fatal("a bad file must not be served")
			}
			if name != "too small" {
				if _, err := os.Stat(filepath.Join(files.dir("p", modelOf(meta)), "f.bin.part")); err == nil {
					t.Fatal("a rejected file must not leave a partial file")
				}
			}
		})
	}
	net := &fakeNet{data: map[string][]byte{}}
	d := NewDownloader(NewFiles(t.TempDir()), net)
	defer d.Close()
	if err := d.Start("p", modelOf(meta), map[string]string{"p/main": "http://insecure.example.org/"}, []string{"insecure.example.org"}); err == nil {
		t.Fatal("an http override must be refused")
	}
	if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); err != nil {
		t.Fatal(err)
	}
	if s := wait(t, d, meta); s.State != "error" || !strings.Contains(s.Error, "404") {
		t.Fatalf("missing file status %+v", s)
	}
}

// TestDownloadResumes cuts a download short, then finishes it from the partial
// file, with and without server range support.
func TestDownloadResumes(t *testing.T) {
	body := []byte(strings.Repeat("0123456789", 300))
	meta := voiceFor(map[string][]byte{"big.bin": body})
	for _, noRange := range []bool{false, true} {
		net := &fakeNet{data: map[string][]byte{"https://models.example.com/r/big.bin": body}, cutAt: 1000, noResu: noRange}
		files := NewFiles(t.TempDir())
		d := NewDownloader(files, net)
		if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); err != nil {
			t.Fatal(err)
		}
		if s := wait(t, d, meta); s.State != "error" || !strings.Contains(s.Error, "resumed") {
			t.Fatalf("interrupted status %+v", s)
		}
		if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); err != nil {
			t.Fatal(err)
		}
		if s := wait(t, d, meta); s.State != "ready" {
			t.Fatalf("resumed status %+v", s)
		}
		if got := net.calls[len(net.calls)-1]; got != 1000 {
			t.Fatalf("resume asked for offset %d, want 1000 (server without range support: %v)", got, noRange)
		}
		d.Close()
	}
}

// TestFilesDetectTampering checks that a file changed on disk is not served.
func TestFilesDetectTampering(t *testing.T) {
	body := []byte("original bytes")
	meta := voiceFor(map[string][]byte{"f.bin": body})
	files := NewFiles(t.TempDir())
	p := filepath.Join(files.dir("p", modelOf(meta)), "f.bin")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, body, 0o600)
	f, _, err := files.Open("p", modelOf(meta), "f.bin")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	os.WriteFile(p, []byte("tampered byte!"), 0o600)
	future := time.Now().Add(time.Hour)
	os.Chtimes(p, future, future)
	if _, _, err := files.Open("p", modelOf(meta), "f.bin"); err == nil {
		t.Fatal("a changed file must not be served")
	}
	if err := files.Delete("p", modelOf(meta)); err != nil {
		t.Fatal(err)
	}
	if n, _ := files.Present("p", modelOf(meta)); n != 0 {
		t.Fatal("delete left files")
	}
}

// TestEgressFetcherRedirects serves a file through an allowed redirect and
// refuses a redirect to a host the source did not declare.
func TestEgressFetcherRedirects(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "payload") }))
	defer cdn.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(cdn.URL, "127.0.0.1", "localhost", 1)+"/blob", http.StatusFound)
	}))
	defer origin.Close()
	f := EgressFetcher{Options: httpegress.Options{AllowPrivate: true, AllowInsecureHTTP: true}}
	start := strings.Replace(origin.URL, "127.0.0.1", "localhost", 1) + "/file"
	resp, err := f.Fetch(context.Background(), start, 0, 100, []string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "payload" {
		t.Fatalf("body %q", b)
	}
	if _, err := f.Fetch(context.Background(), start, 0, 100, nil); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("undeclared redirect host: %v", err)
	}
}

// TestRedirectPolicy checks the host pattern and scheme rules directly.
func TestRedirectPolicy(t *testing.T) {
	u := func(s string) *urlT { x, _ := parseURL(s); return x }
	https := u("https://models.example.com/file")
	http := u("http://models.example.com/file")
	cases := []struct {
		to      string
		current *urlT
		want    bool
	}{
		{"https://models.example.com/x", https, true},
		{"https://a.cdn.example.net/x", https, true},
		{"https://cdn.example.net.evil.com/x", https, false},
		{"https://evilcdn.example.net/x", https, false},
		{"https://10.0.0.1/x", https, false},
		{"ftp://a.cdn.example.net/x", https, false},
		{"http://a.cdn.example.net/x", https, false}, // https must never downgrade to http
		{"http://a.cdn.example.net/x", http, true},   // http may continue from an http hop
		{"https://a.cdn.example.net/x", http, true},  // upgrading is always fine
	}
	for _, c := range cases {
		if got := allowedRedirect(u(c.to), c.current, "models.example.com", []string{"*.cdn.example.net"}); got != c.want {
			t.Errorf("%s from %s: got %v", c.to, c.current.Scheme, got)
		}
	}
}

// urlT and parseURL keep the policy test short.
type urlT = url.URL

// parseURL parses a URL in a test.
func parseURL(s string) (*url.URL, error) { return url.Parse(s) }

// TestDownloadSeveralSources fetches files from two hosts and needs both
// approved before it starts.
func TestDownloadSeveralSources(t *testing.T) {
	a, b := []byte("runtime"), []byte("weights")
	meta := voiceFor(map[string][]byte{"rt.js": a})
	sum := sha256.Sum256(b)
	meta.Sources = append(meta.Sources, pluginmeta.VoiceSource{ID: "weights", BaseURL: "https://cdn.example.net/w/",
		Files: []pluginmeta.VoiceFile{{Path: "w.bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}}})
	net := &fakeNet{data: map[string][]byte{"https://models.example.com/r/rt.js": a, "https://cdn.example.net/w/w.bin": b}}
	d := NewDownloader(NewFiles(t.TempDir()), net)
	defer d.Close()
	if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("one host of two approved: %v", err)
	}
	if err := d.Start("p", modelOf(meta), nil, []string{"cdn.example.net", "models.example.com"}); err != nil {
		t.Fatal(err)
	}
	if s := wait(t, d, meta); s.State != "ready" || s.FilesDone != 2 {
		t.Fatalf("status %+v", s)
	}
}

// TestDownloadApprovalIncludesRedirectHosts checks that a source's declared
// redirect hosts are part of the approved set: approving only the base host
// is refused, and approving both the base host and the redirect pattern is
// accepted. An override drops the redirect hosts from the approved set.
func TestDownloadApprovalIncludesRedirectHosts(t *testing.T) {
	data := []byte("model-bytes")
	sum := sha256.Sum256(data)
	meta := &pluginmeta.Voice{Kind: "tts", Version: "1.0.0", Sources: []pluginmeta.VoiceSource{{
		ID: "main", BaseURL: "https://models.example.com/r/",
		RedirectHosts: []string{"*.hf.co"},
		Files:         []pluginmeta.VoiceFile{{Path: "m.bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}}}}}
	net := &fakeNet{data: map[string][]byte{"https://models.example.com/r/m.bin": data}}

	// Base host only: refused, because the download may also contact *.hf.co.
	d := NewDownloader(NewFiles(t.TempDir()), net)
	defer d.Close()
	if err := d.Start("p", modelOf(meta), nil, []string{"models.example.com"}); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("base host only approved: %v", err)
	}

	// Base host plus redirect pattern: accepted.
	d2 := NewDownloader(NewFiles(t.TempDir()), net)
	defer d2.Close()
	if err := d2.Start("p", modelOf(meta), nil, []string{"*.hf.co", "models.example.com"}); err != nil {
		t.Fatalf("base + redirect approved: %v", err)
	}

	// An override drops the redirect hosts: base host alone is enough again.
	d3 := NewDownloader(NewFiles(t.TempDir()), net)
	defer d3.Close()
	overrides := map[string]string{"p/main": "https://mirror.example.org/m/"}
	if err := d3.Start("p", modelOf(meta), overrides, []string{"mirror.example.org"}); err != nil {
		t.Fatalf("override drops redirects: %v", err)
	}
}
