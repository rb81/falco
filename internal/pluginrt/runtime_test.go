// These tests verify normal plugin execution, helpers, streaming, state and concurrency.
package pluginrt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/httpegress"
	"falco/internal/redact"
)

var (
	sharedEngineOnce sync.Once
	sharedEngine     *WazeroEngine
	sharedEngineErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if sharedEngine != nil {
		_ = sharedEngine.Close(context.Background())
	}
	os.Exit(code)
}

type captureLogger struct {
	mu      sync.Mutex
	entries []string
}

func (l *captureLogger) Log(level, message string, fields json.RawMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, level+":"+message+":"+string(fields))
}

func newTestEngine(t *testing.T) *WazeroEngine {
	t.Helper()
	sharedEngineOnce.Do(func() {
		sharedEngine, sharedEngineErr = NewWazeroEngine(context.Background(), WazeroConfig{})
	})
	if sharedEngineErr != nil {
		t.Fatalf("NewWazeroEngine: %v", sharedEngineErr)
	}
	return sharedEngine
}

type testFileCapability struct {
	calls int
}

func (c *testFileCapability) Execute(context.Context) (json.RawMessage, error) {
	c.calls++
	return json.RawMessage(`{"private":"host-only"}`), nil
}

// TestFileCapabilityIsCallScoped checks the guest sees only an acknowledgement and one use.
func TestFileCapabilityIsCallScoped(t *testing.T) {
	eng := newTestEngine(t)
	capability := &testFileCapability{}
	response, err := eng.Call(context.Background(), Call{
		PluginID: "files", InstanceID: "files-1",
		Code: `export default { async list_files(_req, ctx) {
			const ack = await ctx.files.execute();
			return { ok: ack.ok, privateHidden: ack.private === undefined };
		} };`,
		Operation: "list_files", FileOperation: capability,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(response.Output) != `{"ok":true,"privateHidden":true}` || capability.calls != 1 {
		t.Fatalf("output=%s calls=%d", response.Output, capability.calls)
	}

	_, err = eng.Call(context.Background(), Call{
		PluginID: "files", InstanceID: "files-1",
		Code: `export default { async list_files(_req, ctx) {
			await ctx.files.execute();
			await ctx.files.execute();
			return { ok: true };
		} };`,
		Operation: "list_files", FileOperation: &testFileCapability{},
	})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("second capability use = %v, want permission denied", err)
	}
}

// TestEngineLifecycle verifies independent creation and closing of a WazeroEngine.
func TestEngineLifecycle(t *testing.T) {
	eng, err := NewWazeroEngine(context.Background(), WazeroConfig{MemoryPages: 128})
	if err != nil {
		t.Fatalf("NewWazeroEngine: %v", err)
	}
	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "life",
		InstanceID: "1",
		Code:       `export default { async ping() { return { ok: true }; } };`,
		Operation:  "ping",
		Limits:     Limits{JSMemoryBytes: 1 << 20, Timeout: 5 * time.Second},
	})
	if err != nil || string(resp.Output) != `{"ok":true}` {
		t.Fatalf("Call failed: %v (%s)", err, string(resp.Output))
	}
	if err := eng.Close(context.Background()); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

func destFromServer(t *testing.T, rawURL string) ApprovedDestination {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return ApprovedDestination{
		Scheme:            u.Scheme,
		Hostname:          u.Hostname(),
		Port:              uint16(port),
		AllowPrivate:      true,
		AllowInsecureHTTP: u.Scheme == "http",
	}
}

// TestPluginHelpersAndFrontmatter verifies async operations, helpers, state and redaction.
func TestPluginHelpersAndFrontmatter(t *testing.T) {
	eng := newTestEngine(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer top-secret-key" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
	}))
	defer srv.Close()

	dest := destFromServer(t, srv.URL)
	logger := &captureLogger{}
	redactor, err := redact.New([]string{"top-secret-key"})
	if err != nil {
		t.Fatal(err)
	}
	state := NewMemoryStateStore()

	code := `/*
---
id: test-plugin
name: Test Plugin
version: 1.0.0
adapter: inference
purpose: Exercise helpers.
permissions:
  helpers: [http, log, crypto, time]
---
*/
export default {
  async run(req, ctx) {
    log.info("calling with top-secret-key", { nested: "val top-secret-key" });
    const now = time.now();
    const rnd = crypto.randomBytes(16);
    const digest = crypto.sha256("hello");
    const mac = crypto.hmacSha256("secret", "hello");
    const hexOf = (u8) => Array.from(u8, (b) => b.toString(16).padStart(2, "0")).join("");

    ctx.state.set("session", req.session || "s1");
    const prev = ctx.state.get("session");
    const resp = await http.request({
      method: "GET",
      url: req.url + "/v1/ping",
      headers: {
        Authorization: { secret: "api_key", prefix: "Bearer " }
      }
    });
    ctx.emit({ kind: "progress", status: resp.status });
    return {
      nowPositive: now > 0,
      rndLen: rnd.length,
      sha256: hexOf(digest),
      hmac: hexOf(mac),
      state: prev,
      keys: ctx.state.keys(),
      httpStatus: resp.status,
      httpBody: JSON.parse(resp.body),
      deadlineOk: ctx.deadline > now,
      cancelled: ctx.cancelled()
    };
  }
};`

	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "test-plugin",
		InstanceID: "inst-1",
		Code:       code,
		Operation:  "run",
		Request:    map[string]any{"url": srv.URL, "session": "abc-123"},
		Permissions: Permissions{
			Helpers:      []string{"http", "log", "crypto", "time"},
			Destinations: []ApprovedDestination{dest},
			SecretBindings: []SecretBinding{{
				Setting:  "api_key",
				Scheme:   dest.Scheme,
				Hostname: dest.Hostname,
				Port:     dest.Port,
				Header:   "Authorization",
			}},
		},
		Secrets:  map[string]string{"api_key": "top-secret-key"},
		State:    state,
		Logger:   logger,
		Redactor: redactor,
	})
	if err != nil {
		t.Fatalf("Call failed: %v", err)
	}
	if len(resp.RequestID) != 32 || len(resp.Events) != 1 {
		t.Fatalf("unexpected response metadata: id=%q events=%d", resp.RequestID, len(resp.Events))
	}
	var out struct {
		NowPositive bool           `json:"nowPositive"`
		RndLen      int            `json:"rndLen"`
		SHA256      string         `json:"sha256"`
		HMAC        string         `json:"hmac"`
		State       string         `json:"state"`
		Keys        []string       `json:"keys"`
		HTTPStatus  int            `json:"httpStatus"`
		HTTPBody    map[string]any `json:"httpBody"`
		DeadlineOk  bool           `json:"deadlineOk"`
		Cancelled   bool           `json:"cancelled"`
	}
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		t.Fatalf("unmarshal output: %v (%s)", err, string(resp.Output))
	}
	wantSHA := sha256.Sum256([]byte("hello"))
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte("hello"))
	if !out.NowPositive || out.RndLen != 16 ||
		out.SHA256 != hex.EncodeToString(wantSHA[:]) ||
		out.HMAC != hex.EncodeToString(mac.Sum(nil)) ||
		out.State != "abc-123" || out.HTTPStatus != 200 ||
		!out.DeadlineOk || out.Cancelled {
		t.Fatalf("unexpected output: %+v", out)
	}
	if len(logger.entries) != 1 || strings.Contains(logger.entries[0], "top-secret-key") {
		t.Fatalf("secret leaked into logs: %v", logger.entries)
	}
}

// TestPluginHTTPStream checks pull-based streaming chunks and async ctx.emit.
func TestPluginHTTPStream(t *testing.T) {
	eng := newTestEngine(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for _, chunk := range []string{"data: one\n\n", "data: two\n\n", "data: [DONE]\n\n"} {
			_, _ = io.WriteString(w, chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	dest := destFromServer(t, srv.URL)
	var liveEvents []string
	code := `
export async function streamOp(req, ctx) {
  let seen = "";
  const summary = await http.stream({ method: "POST", url: req.url + "/chat", body: "{}" }, async (chunk) => {
    seen += chunk;
    ctx.emit({ chunk });
  });
  return { status: summary.status, bytes: summary.bytes, seen };
}`

	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "stream-plugin",
		InstanceID: "inst-stream",
		Code:       code,
		Operation:  "streamOp",
		Request:    map[string]any{"url": srv.URL},
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{dest},
		},
		OnEmit: func(ev json.RawMessage) error {
			liveEvents = append(liveEvents, string(ev))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("stream Call failed: %v", err)
	}
	var out struct {
		Status int    `json:"status"`
		Bytes  int    `json:"bytes"`
		Seen   string `json:"seen"`
	}
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != 200 || !strings.Contains(out.Seen, "data: [DONE]") || len(liveEvents) == 0 {
		t.Fatalf("unexpected stream output: %+v events=%v", out, liveEvents)
	}
}

// TestConcurrentPluginCalls verifies isolated concurrent invocations under -race.
func TestConcurrentPluginCalls(t *testing.T) {
	eng := newTestEngine(t)
	code := `
export default {
  async echo(req, ctx) {
    ctx.state.set("id", req.id);
    return { id: ctx.state.get("id") };
  }
};`

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			resp, err := eng.Call(context.Background(), Call{
				PluginID:   "echo",
				InstanceID: "inst-" + strconv.Itoa(n),
				Code:       code,
				Operation:  "echo",
				Request:    map[string]int{"id": n},
			})
			if err != nil {
				errs <- err
				return
			}
			var out struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal(resp.Output, &out); err != nil || out.ID != n {
				errs <- errors.New("unexpected output")
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestStrictDefaultEgressDeniesPrivate checks that default httpegress denies local targets.
func TestStrictDefaultEgressDeniesPrivate(t *testing.T) {
	eng := newTestEngine(t)
	code := `export default { async ping(req) { return await http.request({ method: "GET", url: req.url }); } };`
	_, err := eng.Call(context.Background(), Call{
		PluginID:   "strict",
		InstanceID: "inst",
		Code:       code,
		Operation:  "ping",
		Request:    map[string]string{"url": "https://127.0.0.1:8443/"},
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{{Scheme: "https", Hostname: "127.0.0.1", Port: 8443}},
		},
	})
	if err == nil || !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected denied private egress, got: %v", err)
	}
	// Verify default httpegress rejects IP literals directly.
	if _, err := httpegress.New([]httpegress.Destination{{Hostname: "127.0.0.1", Port: 443}}); !errors.Is(err, httpegress.ErrDenied) {
		t.Fatalf("expected httpegress.ErrDenied, got %v", err)
	}
}

// TestLongStringGrowth verifies a plugin can build a long string piece by piece.
// This is how streamed model replies are assembled; it once aborted the guest
// because the allocator's running total drifted below zero.
func TestLongStringGrowth(t *testing.T) {
	eng := newTestEngine(t)
	resp, err := eng.Call(context.Background(), Call{
		PluginID: "grow", InstanceID: "1", Operation: "run",
		Code: `export default { async run() {
			let s = "";
			for (let i = 0; i < 20000; i++) s += "word" + i + " ";
			return { n: s.length };
		} };`,
		Limits: Limits{Timeout: 20 * time.Second},
	})
	if err != nil || !strings.Contains(string(resp.Output), `"n":`) {
		t.Fatalf("string growth failed: %v (%s)", err, resp.Output)
	}
}

// TestHandleLogWithoutRedactorFailsClosed checks that a logger without a
// redactor never receives raw plugin text, which may carry secrets: the entry
// is replaced by a marker. RuntimeConfig always pairs the two, so this guards
// any future caller that sets a logger but no redactor.
func TestHandleLogWithoutRedactorFailsClosed(t *testing.T) {
	logger := &captureLogger{}
	d := &callDispatcher{call: Call{Logger: logger}}
	if err := d.handleLog(json.RawMessage(`{"level":"info","message":"top-secret-key","fields":{"k":"top-secret-key"}}`)); err != nil {
		t.Fatal(err)
	}
	if len(logger.entries) != 1 {
		t.Fatalf("logged %d entries, want 1", len(logger.entries))
	}
	if strings.Contains(logger.entries[0], "top-secret-key") {
		t.Fatalf("raw plugin text reached the logger: %q", logger.entries[0])
	}
	if !strings.Contains(logger.entries[0], "[REDACTION_FAILED]") {
		t.Fatalf("entry = %q, want the redaction-failed marker", logger.entries[0])
	}
}

// TestNormalizeLimitsRefusesOutputBeyondEngine checks that a call whose output
// limit plus the reactor slack does not fit the engine's memory ceiling is
// refused at validation, instead of silently capping the reactor below the
// host's own length check.
func TestNormalizeLimitsRefusesOutputBeyondEngine(t *testing.T) {
	smallEngine := uint32(32) * 65536 // 2 MiB of WASM memory
	base := Limits{JSMemoryBytes: 256 << 10, Timeout: time.Second}
	tooBig := base
	tooBig.MaxOutputBytes = 2 << 20 // 2 MiB + 1 MiB slack > 2 MiB engine
	if _, err := normalizeLimits(tooBig, smallEngine); !errors.Is(err, ErrInvalidCall) {
		t.Fatalf("oversized output limit: error = %v, want ErrInvalidCall", err)
	}
	fits := base
	fits.MaxOutputBytes = 512 << 10 // 512 KiB + 1 MiB slack <= 2 MiB engine
	if _, err := normalizeLimits(fits, smallEngine); err != nil {
		t.Fatalf("fitting output limit refused: %v", err)
	}
}
