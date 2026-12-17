// This file runs the embedding engine: llama.cpp's llama-server, started by
// Falco as a child process and used only to turn text into vectors.
//
// What is enforced here: the binary and the model must match their pinned
// SHA-256 hashes (when a hash is given), the server listens on loopback only
// behind a random key that is passed in a private file and not on the command
// line, it runs offline with no web page and a minimal environment, it is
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

// MaxInputBytes is the longest text sent to the engine. Longer chunks are cut,
// which keeps a very large chunk setting inside the model's window. The text
// is still found by keyword search in full.
const MaxInputBytes = 12000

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
	// ContextTokens is the window passed to the engine.
	ContextTokens int
	// CPUOnly keeps the engine off the GPU. Otherwise it uses a GPU when the
	// engine finds one and runs on the CPU when it does not.
	CPUOnly bool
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
	// gpuFailed is set when the engine would not start with a GPU but did on
	// the CPU; later starts then skip the GPU. note says so for the page.
	gpuFailed bool
	note      string
	idle      *time.Timer
	busy      int // batches in flight; the idle timer never stops a busy engine
	client    *http.Client
}

// proc is one running child.
type proc struct {
	cmd     *exec.Cmd
	port    int
	key     string
	workdir string
	done    chan struct{}
	stderr  *tail
	// gpu is true when the engine was started with the GPU allowed.
	gpu bool
}

// errFault marks a failure of the engine itself (a server error, a crash or no
// answer in time), as opposed to a text it refused. On the GPU path it makes
// Falco switch to the CPU.
var errFault = errors.New("the embedding engine failed")

// gpuCallTimeout bounds one batch on the GPU path. A GPU that hangs would
// otherwise stall indexing for the full client timeout.
const gpuCallTimeout = 4 * time.Minute

// gpuWindow caps the engine's window on the GPU path. A very large window
// makes the GPU reserve a huge scratch area that small graphics chips cannot
// serve well; chunks are far shorter than this.
const gpuWindow = 4096

// NewServer returns a supervisor. Nothing starts until the first Embed.
func NewServer(cfg ServerConfig) *Server {
	if cfg.ContextTokens == 0 {
		cfg.ContextTokens = 8192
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

// SetCPUOnly turns the GPU off or on. A running engine is restarted on next use.
func (s *Server) SetCPUOnly(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on == s.cfg.CPUOnly {
		return
	}
	s.cfg.CPUOnly, s.gpuFailed, s.note = on, false, ""
	s.retryAfter, s.backoff = time.Time{}, 0
	s.stopLocked()
}

// Note says when the engine fell back to the CPU after a GPU start failed.
func (s *Server) Note() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.note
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
	if err != nil && p.gpu && errors.Is(err, errFault) && ctx.Err() == nil {
		// The GPU path broke: switch to the CPU and try the batch again.
		s.fallBack(p, err)
		if p, err = s.ensure(ctx); err == nil {
			out, err = s.call(ctx, p, inputs)
		}
	}
	s.touch()
	return out, err
}

// fallBack turns the GPU off after p failed on it, stops p, and records why.
func (s *Server) fallBack(p *proc, cause error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != p {
		return
	}
	s.gpuFailed = true
	s.note = "The GPU failed while embedding, so the CPU is used instead: " + cause.Error()
	s.stopLocked()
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
	if p.gpu {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, gpuCallTimeout)
		defer cancel()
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
	run := cfg
	run.CPUOnly = cfg.CPUOnly || s.gpuFailed
	s.starting = true
	s.mu.Unlock()

	p, err := s.start(ctx, run)
	fellBack := ""
	if err != nil && !run.CPUOnly && ctx.Err() == nil {
		// A GPU driver that misbehaves must not take indexing down: try the CPU once.
		first := err
		run.CPUOnly = true
		if p, err = s.start(ctx, run); err == nil {
			fellBack = "The GPU could not be used, so the CPU is used instead: " + first.Error()
		} else {
			err = first
		}
	}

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
	if fellBack != "" {
		s.gpuFailed, s.note = true, fellBack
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
	ctxTokens := cfg.ContextTokens
	if !cfg.CPUOnly && ctxTokens > gpuWindow {
		ctxTokens = gpuWindow
	}
	window := strconv.Itoa(ctxTokens)
	args := []string{"--embeddings", "--pooling", "mean", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--api-key-file", keyFile, "--no-webui", "--offline",
		"-c", window, "-b", window, "-ub", window,
		"--threads", strconv.Itoa(max(1, cfg.Threads)), "--parallel", "1", "-m", cfg.ModelPath}
	if cfg.CPUOnly {
		args = append(args, "--device", "none")
	}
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
	p := &proc{cmd: cmd, port: port, key: key, workdir: workdir, done: make(chan struct{}), stderr: errs, gpu: !cfg.CPUOnly}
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
// exits, or the wait runs out (loading the model takes some seconds).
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
// take it before the engine does; the random key means it could not then be
// mistaken for the engine, and the start would simply fail and be retried.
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
