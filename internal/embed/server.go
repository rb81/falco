// This file runs the embedding engine: llama.cpp's llama-server, started by
// Falco as a child process and used only to turn text into vectors.
//
// What is enforced here: the binary and the model must match their pinned
// SHA-256 hashes (when a hash is given), the server listens on loopback only
// behind a random key that is passed in a private file and not on the command
// line, on Linux the parent checks in /proc that the port answering is the
// child's own socket so another local user's process cannot impersonate the
// engine, it runs offline with no web page and a minimal environment, it is
// started only when there is work and unloaded when idle, and a failing start
// is retried with a growing delay. What is not enforced: a memory ceiling or a
// network ban for the child; those depend on the container Falco runs in.
package embed

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Embedder turns prepared texts into vectors, one per text, in order.
type Embedder interface {
	Embed(ctx context.Context, inputs []string) ([][]float32, error)
}

// ErrRejected means the engine refused a text (for example it is too long).
// Trying the same text again will not help, unlike a connection failure.
var ErrRejected = errors.New("the embedding engine rejected the text")

// MaxInputBytes is the longest single text sent to the engine, a little above
// the piece size the service cuts chunks to. It keeps every text inside the
// engine's small window even when the caller sends something longer.
const MaxInputBytes = 2200

// enginePriority is the "nice" value the engine runs with (higher is more
// polite), so indexing yields to whatever the user is doing on the machine.
const enginePriority = 10

// ServerConfig says what to run and how. Hashes are lowercase hex SHA-256; an
// empty BinarySHA256 skips the binary check (the model hash is always checked).
type ServerConfig struct {
	Binary       string
	BinarySHA256 string
	ModelPath    string
	ModelSHA256  string
	Threads      int
	// Idle is how long the engine stays loaded without work. Zero means never.
	Idle time.Duration
	// ContextTokens is the window passed to the engine; it must hold the
	// longest text (MaxInputBytes) and is used as the batch size too.
	ContextTokens int
	// Pooling is how the model combines token vectors: "last", "cls" or "mean".
	Pooling string
}

// Server supervises one llama-server process.
type Server struct {
	startMu    sync.Mutex // one start at a time, held while the engine loads
	mu         sync.Mutex // guards the fields below; never held while loading
	starting   bool
	cfg        ServerConfig
	proc       *proc
	retryAfter time.Time
	backoff    time.Duration
	lastErr    string
	idle       *time.Timer
	busy       int // batches in flight; the idle timer never stops a busy engine
	client     *http.Client
}

// proc is one running child.
type proc struct {
	cmd     *exec.Cmd
	port    int
	key     string
	workdir string
	done    chan struct{}
	stderr  *tail
}

// errFault marks a failure of the engine itself (a server error, a crash or no
// answer in time), as opposed to a text it refused.
var errFault = errors.New("the embedding engine failed")

// NewServer returns a supervisor. Nothing starts until the first Embed.
func NewServer(cfg ServerConfig) *Server {
	if cfg.ContextTokens == 0 {
		cfg.ContextTokens = 2048
	}
	if cfg.Pooling == "" {
		cfg.Pooling = "mean"
	}
	return &Server{cfg: cfg, client: &http.Client{Timeout: 10 * time.Minute}}
}

// SetThreads changes the thread count. A running engine is restarted on next use.
func (s *Server) SetThreads(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 1 || n == s.cfg.Threads {
		return
	}
	s.cfg.Threads = n
	s.retryAfter, s.backoff = time.Time{}, 0
	s.stopLocked()
}

// SetPooling changes how the engine combines token vectors. A running engine
// is restarted on next use.
func (s *Server) SetPooling(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p == "" || p == s.cfg.Pooling {
		return
	}
	s.cfg.Pooling = p
	s.retryAfter, s.backoff = time.Time{}, 0
	s.stopLocked()
}

// SetModel changes the model file and its pinned hash. A running engine is
// stopped so the next use loads the new one.
func (s *Server) SetModel(path, sha string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if path == s.cfg.ModelPath && sha == s.cfg.ModelSHA256 {
		return
	}
	s.cfg.ModelPath, s.cfg.ModelSHA256 = path, sha
	s.retryAfter, s.backoff = time.Time{}, 0
	s.stopLocked()
}

// State is a short word for the engine: "off" (not loaded), "starting", "ready"
// or "error".
func (s *Server) State() (state, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.starting:
		return "starting", ""
	case s.alive():
		return "ready", ""
	case s.lastErr != "":
		return "error", s.lastErr
	}
	return "off", ""
}

// Stop unloads the engine.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

// alive reports whether the child is running. Callers hold the lock.
func (s *Server) alive() bool {
	if s.proc == nil {
		return false
	}
	select {
	case <-s.proc.done:
		return false
	default:
		return true
	}
}

// stopLocked ends the child and removes its working folder (and key file).
func (s *Server) stopLocked() {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	p := s.proc
	s.proc = nil
	if p == nil {
		return
	}
	if p.cmd.Process != nil {
		killGroup(p.cmd)
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
	}
	_ = os.RemoveAll(p.workdir)
}

// Embed sends the texts to the engine, starting it first if needed.
func (s *Server) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	s.busy++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.busy--
		s.mu.Unlock()
	}()
	p, err := s.ensure(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.call(ctx, p, inputs)
	s.touch()
	return out, err
}

// idleStop unloads the engine when the idle timer fires, unless a batch is
// running (a slow batch must not have the engine killed under it).
func (s *Server) idleStop() {
	s.mu.Lock()
	busy := s.busy > 0
	s.mu.Unlock()
	if busy {
		s.touch()
		return
	}
	s.Stop()
}

// touch restarts the idle countdown after a use.
func (s *Server) touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Idle <= 0 || s.proc == nil {
		return
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(s.cfg.Idle, s.idleStop)
}

// call posts one batch to the running engine and reads the vectors back.
func (s *Server) call(ctx context.Context, p *proc, inputs []string) ([][]float32, error) {
	cut := make([]string, len(inputs))
	for i, in := range inputs {
		cut[i] = cutUTF8(in, MaxInputBytes)
	}
	body, err := json.Marshal(map[string]any{"input": cut, "model": "embedding"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(p.port)+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.key)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: no answer (%v)", errFault, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("read embedding reply: %w", err)
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return nil, fmt.Errorf("%w (status %d)", ErrRejected, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w (status %d): %s", errFault, resp.StatusCode, lastText(p.stderr.String(), 300))
	}
	var reply struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("embedding reply is not valid: %w", err)
	}
	if len(reply.Data) != len(inputs) {
		return nil, fmt.Errorf("embedding engine returned %d vectors for %d texts", len(reply.Data), len(inputs))
	}
	out := make([][]float32, len(inputs))
	for _, d := range reply.Data {
		if d.Index < 0 || d.Index >= len(out) || out[d.Index] != nil || len(d.Embedding) == 0 {
			return nil, errors.New("embedding reply has a bad index or an empty vector")
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}

// ensure returns a running engine, starting one if none is running. A failed
// start is remembered, and further starts wait out a growing delay.
func (s *Server) ensure(ctx context.Context) (*proc, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.mu.Lock()
	if s.alive() {
		p := s.proc
		s.mu.Unlock()
		return p, nil
	}
	s.stopLocked()
	if wait := time.Until(s.retryAfter); wait > 0 {
		detail := s.lastErr
		s.mu.Unlock()
		return nil, fmt.Errorf("embedding engine failed to start, retrying in %s: %s", wait.Round(time.Second), detail)
	}
	cfg := s.cfg
	s.starting = true
	s.mu.Unlock()

	p, err := s.start(ctx, cfg)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting = false
	if err == nil && s.cfg != cfg {
		// Threads or model changed while loading: this engine is already stale.
		killGroup(p.cmd)
		<-p.done
		_ = os.RemoveAll(p.workdir)
		return nil, errors.New("embedding settings changed while the engine was loading")
	}
	if err != nil {
		if s.backoff == 0 {
			s.backoff = 5 * time.Second
		} else if s.backoff < 5*time.Minute {
			s.backoff *= 2
		}
		s.retryAfter = time.Now().Add(s.backoff)
		s.lastErr = err.Error()
		return nil, err
	}
	s.proc, s.backoff, s.lastErr, s.retryAfter = p, 0, "", time.Time{}
	return p, nil
}

// start checks the pinned files, launches the child and waits until it answers.
func (s *Server) start(ctx context.Context, cfg ServerConfig) (*proc, error) {
	if cfg.Binary == "" {
		return nil, errors.New("the embedding engine is not installed")
	}
	if cfg.BinarySHA256 != "" {
		if err := checkHash(cfg.Binary, cfg.BinarySHA256); err != nil {
			return nil, fmt.Errorf("embedding engine binary: %w", err)
		}
	}
	if err := checkHash(cfg.ModelPath, cfg.ModelSHA256); err != nil {
		return nil, fmt.Errorf("embedding model: %w", err)
	}
	workdir, err := os.MkdirTemp("", "falco-embed-")
	if err != nil {
		return nil, fmt.Errorf("create engine folder: %w", err)
	}
	keyBytes := make([]byte, 24)
	if _, err := rand.Read(keyBytes); err != nil {
		_ = os.RemoveAll(workdir)
		return nil, err
	}
	key := hex.EncodeToString(keyBytes)
	keyFile := filepath.Join(workdir, "key")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		_ = os.RemoveAll(workdir)
		return nil, fmt.Errorf("write engine key: %w", err)
	}
	port, err := freePort()
	if err != nil {
		_ = os.RemoveAll(workdir)
		return nil, err
	}
	window := strconv.Itoa(cfg.ContextTokens)
	// One slot and a window that holds one text: the texts are short, so the
	// engine never reserves memory for a long one. --device none keeps it off
	// any GPU a build might find; the engine is CPU-only by design.
	args := []string{"--embeddings", "--pooling", cfg.Pooling, "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--api-key-file", keyFile, "--no-webui", "--offline",
		"-c", window, "-b", window, "-ub", window,
		"--threads", strconv.Itoa(max(1, cfg.Threads)), "--parallel", "1", "-m", cfg.ModelPath, "--device", "none"}
	cmd := exec.Command(cfg.Binary, args...)
	cmd.Dir = workdir
	// No Falco secrets reach the child: it gets only what it needs to run.
	cmd.Env = []string{"HOME=" + workdir, "LC_ALL=C.UTF-8", "LD_LIBRARY_PATH=" + filepath.Dir(cfg.Binary), "PATH=/usr/bin:/bin"}
	setGroup(cmd)
	errs := &tail{limit: 4096}
	cmd.Stderr, cmd.Stdout = errs, io.Discard
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(workdir)
		if errors.Is(err, os.ErrNotExist) {
			if why := explainStartFailure(cfg.Binary); why != "" {
				return nil, errors.New("start embedding engine: " + why)
			}
		}
		return nil, fmt.Errorf("start embedding engine: %w", err)
	}
	lowerPriority(cmd)
	p := &proc{cmd: cmd, port: port, key: key, workdir: workdir, done: make(chan struct{}), stderr: errs}
	go func() { _ = cmd.Wait(); close(p.done) }()
	if err := s.waitReady(ctx, p); err != nil {
		killGroup(cmd)
		<-p.done
		_ = os.RemoveAll(workdir)
		return nil, err
	}
	return p, nil
}

// waitReady polls the engine's health address until it answers, the child
// exits, or the wait runs out (loading the model takes some seconds). An
// answer counts only when the listening socket belongs to the child; where
// the system cannot show that, the start fails rather than trust the answer,
// so a process that grabbed the port before the engine bound it cannot
// impersonate the engine and receive the run key and the texts sent to it
// (off Linux no ownership check exists and the answer is trusted, as
// documented in docs/embeddings.md).
func (s *Server) waitReady(ctx context.Context, p *proc) error {
	deadline := time.Now().Add(2 * time.Minute)
	url := "http://127.0.0.1:" + strconv.Itoa(p.port) + "/health"
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			return fmt.Errorf("embedding engine exited while starting: %s", p.stderr.String())
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := s.client.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			held, checked := portHeldBy(p.cmd.Process.Pid, p.port)
			if checked && !held {
				return errors.New("the engine port is answered by another process, not the engine child")
			}
			if !checked && !portCheckOptional {
				return errors.New("cannot verify that the engine port belongs to the engine child: kernel socket tables are unreadable")
			}
			return nil
		}
	}
	return errors.New("embedding engine did not become ready in time")
}

// checkHash compares a file's SHA-256 with the expected value.
func checkHash(path, want string) error {
	if want == "" {
		return errors.New("no pinned hash")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want) {
		return errors.New("file does not match its pinned hash")
	}
	return nil
}

// freePort asks the system for an unused loopback port. Another program could
// take it before the engine does; waitReady then refuses the start because
// the listening socket does not belong to the child, and the failed start is
// retried with a growing delay.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// tail keeps the last bytes written to it, for error messages.
type tail struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

// Write appends p and drops the oldest bytes beyond the limit.
func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = t.buf[len(t.buf)-t.limit:]
	}
	return len(p), nil
}

// String returns the kept bytes as one trimmed line of text.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(strings.Fields(strings.ToValidUTF8(string(t.buf), "")), " ")
}

// lastText returns the last n bytes of s, cut on a character boundary, so an
// error can show the end of the engine's own log.
func lastText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-n:], "")
}
