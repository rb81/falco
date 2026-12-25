// This file tests the engine supervisor against a stand-in server. The test
// program itself plays the part of llama-server: when it is started with the
// engine's first argument it serves the same two addresses instead of running
// tests.
package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain switches to the stand-in server when started as the engine.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--embeddings" {
		fakeEngine()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--sleeper" {
		for {
			time.Sleep(time.Hour) // holds no socket; the parent kills us
		}
	}
	os.Exit(m.Run())
}

// fakeEngine serves /health and /v1/embeddings like llama-server. The first
// value of each vector is 1 when a Falco secret leaked into its environment.
func fakeEngine() {
	fs := flag.NewFlagSet("fake", flag.ContinueOnError)
	port := fs.String("port", "", "")
	keyFile := fs.String("api-key-file", "", "")
	for _, name := range []string{"pooling", "host", "c", "b", "ub", "threads", "parallel", "m"} {
		fs.String(name, "", "")
	}
	fs.String("device", "", "")
	fs.Bool("embeddings", false, "")
	fs.Bool("no-webui", false, "")
	fs.Bool("offline", false, "")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil {
		os.Exit(3)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	// /args lets a test see exactly how the engine was started.
	mux.HandleFunc("/args", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Join(os.Args[1:], " "))) })
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+string(key) {
			w.WriteHeader(401)
			return
		}
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var data []item
		for i, text := range in.Input {
			if strings.Contains(text, "TOOLONG") {
				w.WriteHeader(400)
				return
			}
			leak := float32(0)
			if os.Getenv("FALCO_SECRET_TEST") != "" {
				leak = 1
			}
			data = append([]item{{Index: i, Embedding: []float32{leak, float32(len(text))}}}, data...)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	_ = http.ListenAndServe("127.0.0.1:"+*port, mux)
}

// hashOf returns the SHA-256 of a file as hex.
func hashOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// testServer builds a supervisor around the stand-in and a small model file.
func testServer(t *testing.T) *Server {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(model, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Binary: exe, BinarySHA256: hashOf(t, exe), ModelPath: model, ModelSHA256: hashOf(t, model), Threads: 1})
	t.Cleanup(s.Stop)
	return s
}

// TestServerEmbedsAndKeepsSecretsOut starts the engine, embeds, checks that the
// reply is put back in order and that no Falco secret reached the child.
func TestServerEmbedsAndKeepsSecretsOut(t *testing.T) {
	t.Setenv("FALCO_SECRET_TEST", "hunter2")
	s := testServer(t)
	vecs, err := s.Embed(context.Background(), []string{"a", "bbb"})
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in answers in reverse order; Embed must restore the order.
	if len(vecs) != 2 || vecs[0][1] != 1 || vecs[1][1] != 3 {
		t.Fatalf("order: %v", vecs)
	}
	if vecs[0][0] != 0 {
		t.Fatal("a Falco secret reached the engine's environment")
	}
	if state, _ := s.State(); state != "ready" {
		t.Fatalf("state %q", state)
	}
	s.Stop()
	if state, _ := s.State(); state != "off" {
		t.Fatalf("state after stop %q", state)
	}
}

// TestServerRejectedText checks that a refused text is told apart from a failure.
func TestServerRejectedText(t *testing.T) {
	s := testServer(t)
	if _, err := s.Embed(context.Background(), []string{"TOOLONG"}); !errors.Is(err, ErrRejected) {
		t.Fatalf("want ErrRejected, got %v", err)
	}
}

// TestServerRefusesWrongFiles checks that a changed model or binary is never
// started, and that a failed start is not retried at once.
func TestServerRefusesWrongFiles(t *testing.T) {
	s := testServer(t)
	s.cfg.ModelSHA256 = strings.Repeat("0", 64)
	if _, err := s.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "pinned hash") {
		t.Fatalf("wrong model hash: %v", err)
	}
	if _, err := s.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "retrying in") {
		t.Fatalf("no backoff: %v", err)
	}
	if state, _ := s.State(); state != "error" {
		t.Fatalf("state %q", state)
	}
	s2 := testServer(t)
	s2.cfg.BinarySHA256 = strings.Repeat("1", 64)
	if _, err := s2.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("wrong binary hash: %v", err)
	}
	s3 := NewServer(ServerConfig{})
	if _, err := s3.Embed(context.Background(), []string{"x"}); err == nil {
		t.Fatal("started with no binary")
	}
}

// TestServerIdleUnload checks that the engine is unloaded after the idle time
// and starts again on the next use.
func TestServerIdleUnload(t *testing.T) {
	s := testServer(t)
	s.cfg.Idle = 300 * time.Millisecond
	if _, err := s.Embed(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if state, _ := s.State(); state == "off" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("engine was not unloaded")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := s.Embed(context.Background(), []string{"a"}); err != nil {
		t.Fatalf("restart after unload: %v", err)
	}
}

// TestPortHeldBy checks the socket-ownership read on Linux: a listener held by
// the caller is recognized, a port nobody listens on and a dead process are
// verified as holding nothing.
func TestPortHeldBy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("socket ownership is read from /proc on Linux only")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	if held, checked := portHeldBy(os.Getpid(), port); !checked || !held {
		t.Fatalf("own listener not recognized: held %v checked %v", held, checked)
	}
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := other.Addr().(*net.TCPAddr).Port
	_ = other.Close()
	if held, checked := portHeldBy(os.Getpid(), free); !checked || held {
		t.Fatalf("port with no listener reported held: held %v checked %v", held, checked)
	}
	pid := 999999
	for pid < 1<<22 {
		if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); errors.Is(err, os.ErrNotExist) {
			break
		}
		pid++
	}
	if held, checked := portHeldBy(pid, port); !checked || held {
		t.Fatalf("process that does not exist reported as holder: held %v checked %v", held, checked)
	}
}

// TestWaitReadyRejectsImpostor checks that a health answer from a process that
// is not the child fails the start, so a local process that grabbed the port
// cannot pose as the engine and receive the run key and the texts. It runs on
// Linux only, where socket ownership is visible.
func TestWaitReadyRejectsImpostor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("socket ownership is read from /proc on Linux only")
	}
	// The impostor: any local server that answers every request with 200.
	impostor, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer impostor.Close()
	go func() {
		_ = http.Serve(impostor, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}()
	// The child: a process of ours that holds no socket at all.
	cmd := exec.Command(os.Args[0], "--sleeper")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	p := &proc{cmd: cmd, port: impostor.Addr().(*net.TCPAddr).Port, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	s := NewServer(ServerConfig{})
	err = s.waitReady(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "another process") {
		t.Fatalf("impostor accepted as the engine: %v", err)
	}
}

// TestWaitReadyRefusesUnverifiedPort checks that a health answer is refused
// when socket ownership cannot be determined (here: the kernel tables are
// unreadable), so an impostor never receives the run key and the texts on
// Linux. Off Linux no ownership check exists and the answer is trusted, as
// documented.
func TestWaitReadyRefusesUnverifiedPort(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("socket ownership is read from /proc on Linux only")
	}
	// Unreadable kernel tables: a directory cannot be read as a file.
	old := kernelTables
	kernelTables = []string{t.TempDir()}
	t.Cleanup(func() { kernelTables = old })
	// The impostor: any local server that answers every request with 200.
	impostor, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer impostor.Close()
	go func() {
		_ = http.Serve(impostor, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}()
	// The child: a process of ours that holds no socket at all.
	cmd := exec.Command(os.Args[0], "--sleeper")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	p := &proc{cmd: cmd, port: impostor.Addr().(*net.TCPAddr).Port, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	s := NewServer(ServerConfig{})
	err = s.waitReady(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "cannot verify") {
		t.Fatalf("unverified impostor accepted as the engine: %v", err)
	}
}

// TestListenInodesSkipsMissingTables checks that a kernel table that does not
// exist (a kernel without IPv6 has no tcp6 table) is skipped while a readable
// one is parsed, and that no readable table at all is an error.
func TestListenInodesSkipsMissingTables(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("kernel TCP tables are read from /proc on Linux only")
	}
	dir := t.TempDir()
	old := kernelTables
	t.Cleanup(func() { kernelTables = old })
	// One LISTEN row for port 4321 (0x10E1) with inode 99; the parser reads
	// the local address (field 1), the state (field 3) and the inode (field 9).
	table := filepath.Join(dir, "tcp")
	row := "0: 0100007F:10E1 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 99 1 0000000000000000\n"
	if err := os.WriteFile(table, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	kernelTables = []string{filepath.Join(dir, "missing"), table}
	inodes, err := listenInodes(4321)
	if err != nil || !inodes["99"] {
		t.Fatalf("listening socket not found beside a missing table: %v %v", inodes, err)
	}
	if inodes, err := listenInodes(9999); err != nil || len(inodes) != 0 {
		t.Fatalf("unexpected listener on another port: %v %v", inodes, err)
	}
	kernelTables = []string{filepath.Join(dir, "missing")}
	if _, err := listenInodes(4321); err == nil {
		t.Fatal("no readable kernel table accepted")
	}
}

// TestRealEngine runs the real llama-server and model when FALCO_TEST_LLAMA and
// FALCO_TEST_MODEL name them. It checks that related texts score higher than
// unrelated ones. It is skipped otherwise.
func TestRealEngine(t *testing.T) {
	bin, model := os.Getenv("FALCO_TEST_LLAMA"), os.Getenv("FALCO_TEST_MODEL")
	if bin == "" || model == "" {
		t.Skip("set FALCO_TEST_LLAMA and FALCO_TEST_MODEL to run against the real engine")
	}
	s := NewServer(ServerConfig{Binary: bin, ModelPath: model, ModelSHA256: hashOf(t, model), Threads: 2})
	t.Cleanup(s.Stop)
	m, _ := Lookup(DefaultModelID())
	vecs, err := s.Embed(context.Background(), []string{
		m.Prepare(Query, "", "when do I have to pay Acme?"),
		m.Prepare(Document, "", "The invoice from Acme Corp is due on 14 January."),
		m.Prepare(Document, "", "Our hiking trip covers 12 km of coastal path."),
	})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := Shorten(vecs[0], m.DefaultDims)
	a, _ := Shorten(vecs[1], m.DefaultDims)
	b, _ := Shorten(vecs[2], m.DefaultDims)
	if len(vecs[0]) != m.DefaultDims || Dot(q, a) <= Dot(q, b) {
		t.Fatalf("ranking wrong: %d dims, %v vs %v", len(vecs[0]), Dot(q, a), Dot(q, b))
	}
}

// TestServerStartsCPUOnlyWithModelPooling checks the engine is started with the
// model's pooling, a small one-slot window, and no GPU.
func TestServerStartsCPUOnlyWithModelPooling(t *testing.T) {
	s := testServer(t)
	s.SetPooling("last")
	if _, err := s.Embed(context.Background(), []string{"hello"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	port := s.proc.port
	s.mu.Unlock()
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/args")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	args := string(raw)
	for _, want := range []string{"--pooling last", "--device none", "-c 2048", "-ub 2048", "--parallel 1"} {
		if !strings.Contains(args, want) {
			t.Errorf("engine arguments %q lack %q", args, want)
		}
	}
	// A new pooling restarts the engine on next use.
	s.SetPooling("cls")
	if st, _ := s.State(); st == "ready" {
		t.Fatal("engine kept running with the old pooling")
	}
}

// TestIdleStopSparesBusyEngine checks the idle timer leaves the engine alone
// while a batch is in flight.
func TestIdleStopSparesBusyEngine(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "m.gguf")
	if err := os.WriteFile(model, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Binary: exe, ModelPath: model, ModelSHA256: hashOf(t, model), Threads: 1, Idle: time.Hour})
	t.Cleanup(s.Stop)
	if _, err := s.Embed(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.busy++
	s.mu.Unlock()
	s.idleStop()
	if st, _ := s.State(); st != "ready" {
		t.Fatalf("busy engine was stopped: %s", st)
	}
	s.mu.Lock()
	s.busy--
	s.mu.Unlock()
	s.idleStop()
	if st, _ := s.State(); st == "ready" {
		t.Fatal("idle engine was not stopped")
	}
}
