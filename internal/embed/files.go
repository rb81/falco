// This file manages the model files on disk and the downloads (the engine, see
// runtime.go, comes first when it is needed). A model is ready only when its file
// is present with the pinned size; the full hash is checked every time the
// engine starts (see server.go). A model can be downloaded on request from its
// fixed public address (only the model file is fetched, no user text is sent)
// or placed in the folder by hand for a machine that is offline. A download is
// written to a temporary file, checked against the pinned hash and only then
// moved into place; a file that does not match is deleted.
package embed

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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// FileState says whether a model file can be used.
type FileState struct {
	Present bool
	// Bytes is the size on disk.
	Bytes int64
}

// Download is the progress of one model download.
type Download struct {
	Model string
	Done  int64
	Total int64
	// Err is set when the download failed; Finished when it ended either way.
	Err      string
	Finished bool
}

// downloads tracks the one running download.
type downloads struct {
	mu     sync.Mutex
	cur    *Download
	cancel context.CancelFunc
}

// ModelPath is where a model's file lives.
func (s *Service) ModelPath(m Model) string { return filepath.Join(s.dir, m.File) }

// FileState reports whether a model file is in place with the pinned size.
func (s *Service) FileState(m Model) FileState {
	fi, err := os.Stat(s.ModelPath(m))
	if err != nil || !fi.Mode().IsRegular() {
		return FileState{}
	}
	return FileState{Present: fi.Size() == m.Bytes, Bytes: fi.Size()}
}

// Downloading returns the current or last download, or nil.
func (s *Service) Downloading() *Download {
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if s.dl.cur == nil {
		return nil
	}
	c := *s.dl.cur
	return &c
}

// StartDownload fetches a model's file in the background. Only one download
// runs at a time; asking again while one runs is an error.
func (s *Service) StartDownload(modelID string) error {
	m, ok := Lookup(modelID)
	if !ok {
		return ErrInvalid
	}
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if s.dl.cur != nil && !s.dl.cur.Finished {
		return errors.New("a download is already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	total := int64(0)
	if !s.FileState(m).Present {
		total = m.Bytes
	}
	if s.NeedsEngine() {
		if rt, ok := s.Runtime(); ok {
			total += rt.Bytes
		}
	}
	s.dl.cur, s.dl.cancel = &Download{Model: m.ID, Total: total}, cancel
	go func() {
		err := s.fetch(ctx, m)
		s.dl.mu.Lock()
		defer s.dl.mu.Unlock()
		s.dl.cur.Finished = true
		if err != nil {
			s.dl.cur.Err = err.Error()
		}
		s.wakeUp()
	}()
	return nil
}

// CancelDownload stops a running download and deletes its partial file.
func (s *Service) CancelDownload() {
	s.dl.mu.Lock()
	defer s.dl.mu.Unlock()
	if s.dl.cancel != nil {
		s.dl.cancel()
	}
}

// fetch installs everything a model needs: first the engine, when Falco manages
// it and it is missing, then the model file.
func (s *Service) fetch(ctx context.Context, m Model) error {
	if s.NeedsEngine() {
		if err := s.installRuntime(ctx); err != nil {
			return err
		}
	}
	if s.FileState(m).Present {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create model folder: %w", err)
	}
	part, err := s.download(ctx, m.URL, m.Bytes, m.SHA256, s.dir)
	if err != nil {
		return fmt.Errorf("download model: %w", err)
	}
	defer os.Remove(part)
	return os.Rename(part, s.ModelPath(m))
}

// download fetches one https address into a temporary file inside dir and
// returns its path. The file must have exactly the pinned size and SHA-256 or
// it is deleted and an error is returned.
func (s *Service) download(ctx context.Context, address string, size int64, sum, dir string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" {
		return "", errors.New("address must be https")
	}
	part, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", fmt.Errorf("create download file: %w", err)
	}
	ok := false
	defer func() {
		part.Close()
		if !ok {
			os.Remove(part.Name())
		}
	}()
	client := s.client
	if client == nil {
		client = &http.Client{
			Timeout: 2 * time.Hour,
			// Every redirect (hosts serve files from a CDN) must stay on https.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || len(via) > 5 {
					return errors.New("redirect refused")
				}
				return nil
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	h := sha256.New()
	// One byte more than pinned, so a file that is too big is seen as too big.
	n, err := io.Copy(io.MultiWriter(part, h, &progress{s: s}), io.LimitReader(resp.Body, size+1))
	if err != nil {
		return "", err
	}
	if n != size || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), sum) {
		return "", errors.New("the file does not match the pinned size and hash; it was deleted")
	}
	if err := part.Close(); err != nil {
		return "", err
	}
	ok = true
	return part.Name(), nil
}

// progress counts bytes written into the download status.
type progress struct{ s *Service }

// Write records n more bytes.
func (p *progress) Write(b []byte) (int, error) {
	p.s.dl.mu.Lock()
	p.s.dl.cur.Done += int64(len(b))
	p.s.dl.mu.Unlock()
	return len(b), nil
}
