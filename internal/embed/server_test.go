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
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain switches to the stand-in server when started as the engine.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--list-devices" {
		fmt.Println("Available devices:\n  Vulkan0: Test GPU (RPL) (14000 MiB, 13000 MiB free)")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--embeddings" {
		fakeEngine()
		return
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
	device := fs.String("device", "", "")
	fs.Bool("embeddings", false, "")
	fs.Bool("no-webui", false, "")
	fs.Bool("offline", false, "")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	// A model whose name says "gpufail" stands for a broken GPU driver: the
	// engine only starts when the GPU is switched off.
	if m := fs.Lookup("m"); strings.Contains(m.Value.String(), "gpufail") && *device != "none" {
		os.Exit(4)
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil {
		os.Exit(3)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+string(key) {
			w.WriteHeader(401)
			return
		}
		// A model named "gpu500" stands for a GPU that starts but then errors.
		if strings.Contains(fs.Lookup("m").Value.String(), "gpu500") && *device != "none" {
			w.WriteHeader(500)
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
	m, _ := Lookup("embeddinggemma-2-q8")
	vecs, err := s.Embed(context.Background(), []string{
		m.Prepare(Query, "", "when do I have to pay Acme?"),
		m.Prepare(Document, "", "The invoice from Acme Corp is due on 14 January."),
		m.Prepare(Document, "", "Our hiking trip covers 12 km of coastal path."),
	})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := Shorten(vecs[0], 256)
	a, _ := Shorten(vecs[1], 256)
	b, _ := Shorten(vecs[2], 256)
	if len(vecs[0]) != 768 || Dot(q, a) <= Dot(q, b) {
		t.Fatalf("ranking wrong: %d dims, %v vs %v", len(vecs[0]), Dot(q, a), Dot(q, b))
	}
}

// TestServerFallsBackToCPU checks that a start that fails with the GPU is
// retried on the CPU, that the fallback is remembered and explained, and that
// CPU-only mode never touches the GPU.
func TestServerFallsBackToCPU(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "gpufail.gguf")
	if err := os.WriteFile(model, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Binary: exe, ModelPath: model, ModelSHA256: hashOf(t, model), Threads: 1})
	t.Cleanup(s.Stop)
	if _, err := s.Embed(context.Background(), []string{"hello"}); err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if !strings.Contains(s.Note(), "CPU is used instead") {
		t.Fatalf("note %q", s.Note())
	}
	// Switching the GPU choice clears the note; CPU only starts cleanly.
	s.SetCPUOnly(true)
	if s.Note() != "" {
		t.Fatalf("note kept: %q", s.Note())
	}
	if _, err := s.Embed(context.Background(), []string{"hello"}); err != nil || s.Note() != "" {
		t.Fatalf("cpu only: %v %q", err, s.Note())
	}
}

// TestServerSwitchesToCPUWhenGPUErrors checks a GPU that starts but then fails
// a request makes the engine fall back to the CPU and answer the same batch.
func TestServerSwitchesToCPUWhenGPUErrors(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "gpu500.gguf")
	if err := os.WriteFile(model, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Binary: exe, ModelPath: model, ModelSHA256: hashOf(t, model), Threads: 1})
	t.Cleanup(s.Stop)
	out, err := s.Embed(context.Background(), []string{"hello"})
	if err != nil || len(out) != 1 {
		t.Fatalf("batch not answered after the switch: %v", err)
	}
	if !strings.Contains(s.Note(), "CPU is used instead") {
		t.Fatalf("note %q", s.Note())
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
