// End-to-end test of the assembled application: it starts the real server on a
// loopback port, drives it only through its HTTP API with a fake
// OpenAI-compatible provider, and checks the whole chat, worker, model-test,
// redaction and Exa rules together.
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testKey      = "sk-e2e-secret-key-1234567890"
	testPassword = "correct horse battery staple"
)

// fakeProvider answers like an OpenAI-compatible server. The model name "bad"
// always fails so the no-save rule can be checked. Orchestrator requests (they
// offer a "spawn" tool) start one worker, then answer once its result is in the
// conversation; worker requests complete at once.
func fakeProvider(t *testing.T, calls *atomic.Int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &req)
		if r.Header.Get("Authorization") != "Bearer "+testKey || req.Model == "bad" {
			http.Error(w, `{"error":"nope"}`, http.StatusInternalServerError)
			return
		}
		reply := func(finish string, msg map[string]any) {
			msg["role"] = "assistant"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "x", "object": "chat.completion", "model": req.Model,
				"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": msg}},
				"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1},
			})
		}
		call := func(id, name, args string) {
			reply("tool_calls", map[string]any{"content": nil, "tool_calls": []any{map[string]any{
				"id": id, "type": "function", "function": map[string]string{"name": name, "arguments": args}}}})
		}
		hasTool := func(name string) bool {
			for _, tl := range req.Tools {
				if tl.Function.Name == name {
					return true
				}
			}
			return false
		}
		body := string(raw)
		switch {
		case hasTool("echo"):
			call("c1", "echo", `{"text":"ping"}`)
		case hasTool("spawn"):
			switch {
			case strings.Contains(body, "found it"):
				reply("stop", map[string]any{"content": "All done: found it. (" + testKey + ")"})
			case strings.Contains(body, "spawn"+"ed") || strings.Contains(body, `\"task_id\"`):
				reply("stop", map[string]any{"content": "Worker started."})
			default:
				call("c2", "spawn", `{"goal":"look something up","profile":"w1"}`)
			}
		case strings.Contains(body, "single word OK"):
			reply("stop", map[string]any{"content": "OK"})
		default:
			reply("stop", map[string]any{"content": `{"output":"found it","summary":"done"}`})
		}
	}))
}

// client is a tiny API client that keeps the session cookie and CSRF token.
type client struct {
	t      *testing.T
	base   string
	origin string
	http   *http.Client
	csrf   string
}

// do sends a JSON request and returns the status and body.
func (c *client) do(method, path string, body any) (int, string) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("X-Falco-Request", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", c.origin)
		if c.csrf != "" {
			req.Header.Set("X-Falco-CSRF", c.csrf)
		}
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

// must requires a status.
func (c *client) must(want int, method, path string, body any) string {
	c.t.Helper()
	got, text := c.do(method, path, body)
	if got != want {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, got, want, text)
	}
	return text
}

// login performs first-run setup (if needed) and login.
func (c *client) login(setup bool) {
	c.t.Helper()
	if setup {
		c.must(http.StatusNoContent, "POST", "/api/auth/setup", map[string]string{"password": testPassword})
	}
	c.must(http.StatusNoContent, "POST", "/api/auth/login", map[string]string{"password": testPassword})
	var s struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/auth/session", nil)), &s); err != nil {
		c.t.Fatal(err)
	}
	c.csrf = s.CSRF
}

// started is a running application.
type started struct {
	app    *App
	cancel context.CancelFunc
	done   chan error
	c      *client
}

// startApp opens the application on dir and serves it on a loopback port.
func startApp(t *testing.T, dir string) *started {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	a, err := New(ctx, Options{DataDir: dir, Origin: origin})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, ln, "", "") }()
	jar, _ := cookiejar.New(nil)
	return &started{app: a, cancel: cancel, done: done,
		c: &client{t: t, base: origin, origin: origin, http: &http.Client{Jar: jar, Timeout: 120 * time.Second}}}
}

// stop shuts the application down and waits for it.
func (s *started) stop(t *testing.T) {
	t.Helper()
	s.cancel()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("shutdown timed out")
	}
	_ = s.app.Close()
}

// startAppBare builds the application without starting its background loops
// or HTTP server. Tests that only call app methods directly use it so their
// fixtures cannot race the waker's startup sweep or the startup prune: a
// freshly created event stays undelivered until the test says so.
func startAppBare(t *testing.T, dir string) *App {
	t.Helper()
	a, err := New(context.Background(), Options{DataDir: dir, Origin: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// eventually polls until fn is true.
func eventually(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestEndToEnd covers setup, model tests, chat with a worker, redaction, Exa
// rules and a restart.
func TestEndToEnd(t *testing.T) {
	var calls atomic.Int64
	provider := fakeProvider(t, &calls)
	defer provider.Close()
	dir := t.TempDir()
	s := startApp(t, dir)
	c := s.c

	// Nothing works before login; setup works once.
	if code, _ := c.do("GET", "/api/status", nil); code != http.StatusUnauthorized {
		t.Fatalf("status before login: %d", code)
	}
	c.login(true)
	c.must(http.StatusConflict, "POST", "/api/auth/setup", map[string]string{"password": testPassword})

	// Provider with a key; the key is write-only.
	c.must(http.StatusBadRequest, "POST", "/api/providers", map[string]any{"id": "p1", "name": "Fake", "base_url": provider.URL + "/v1", "api_key": testKey, "approve": true})
	c.must(http.StatusCreated, "POST", "/api/providers", map[string]any{"id": "p1", "name": "Fake", "base_url": provider.URL + "/v1", "api_key": testKey,
		"approve": true, "allow_insecure_http": true, "allow_private_network": true})
	models := c.must(http.StatusOK, "GET", "/api/models", nil)
	if strings.Contains(models, testKey) || !strings.Contains(models, `"api_key"`) {
		t.Fatalf("models reply leaks or hides the key wrongly: %s", models)
	}

	// A failing model is never saved; a good one is.
	code, text := c.do("PUT", "/api/roles/orchestrator", map[string]any{"instance_id": "p1", "model": "bad"})
	if code != http.StatusUnprocessableEntity || !strings.Contains(text, `"saved":false`) {
		t.Fatalf("bad model: %d %s", code, text)
	}
	if got := c.must(http.StatusOK, "GET", "/api/models", nil); !strings.Contains(got, `"orchestrator":null`) {
		t.Fatalf("failing model was saved: %s", got)
	}
	for _, role := range []string{"orchestrator", "worker"} {
		c.must(http.StatusOK, "PUT", "/api/roles/"+role, map[string]any{"instance_id": "p1", "model": "good", "stream": false})
	}
	c.must(http.StatusOK, "PUT", "/api/worker-models/w1", map[string]any{"instance_id": "p1", "model": "good", "stream": false})
	if code, _ := c.do("PUT", "/api/worker-models/w2", map[string]any{"instance_id": "p1", "model": "bad"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad worker model accepted: %d", code)
	}
	// With the test skipped, the model that fails the check is still saved.
	c.must(http.StatusOK, "PUT", "/api/worker-models/w2", map[string]any{"instance_id": "p1", "model": "bad", "skip_test": true})
	c.must(http.StatusOK, "PUT", "/api/worker-models/w3", map[string]any{"instance_id": "p1", "model": "good", "stream": false, "inputs": []string{"image"}})
	if got := c.must(http.StatusOK, "GET", "/api/models", nil); !strings.Contains(got, `"inputs":["text","image"]`) {
		t.Fatalf("saved inputs missing from the model list: %s", got)
	}
	if code, _ := c.do("PUT", "/api/worker-models/w4", map[string]any{"instance_id": "p1", "model": "good", "inputs": []string{"video"}}); code != http.StatusBadRequest {
		t.Fatalf("unknown input type accepted: %d", code)
	}
	// A media preset saves its options (the audio voice); media presets skip
	// the capability test because it would create a file. Options the plugin
	// does not declare are refused.
	c.must(http.StatusOK, "PUT", "/api/worker-models/tts1", map[string]any{"instance_id": "p1", "model": "some-tts", "stream": false,
		"capabilities": []string{"audio"}, "mode": "one-shot", "options": map[string]any{"audio_voice": "alloy"}})
	if got := c.must(http.StatusOK, "GET", "/api/models", nil); !strings.Contains(got, `"options":{"audio_voice":"alloy"}`) {
		t.Fatalf("saved options missing from the model list: %s", got)
	}
	if code, _ := c.do("PUT", "/api/worker-models/tts2", map[string]any{"instance_id": "p1", "model": "some-tts", "capabilities": []string{"audio"},
		"mode": "one-shot", "options": map[string]any{"bogus": 1}}); code != http.StatusBadRequest {
		t.Fatalf("undeclared option accepted: %d", code)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/worker-models/tts1", nil)
	c.must(http.StatusNoContent, "DELETE", "/api/worker-models/w3", nil)
	c.must(http.StatusNoContent, "DELETE", "/api/worker-models/w2", nil)
	if code, _ := c.do("DELETE", "/api/providers/p1", nil); code != http.StatusConflict {
		t.Fatalf("provider in use deleted: %d", code)
	}

	// Chat: the orchestrator starts a worker and reports its result.
	var conv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusCreated, "POST", "/api/conversations", nil)), &conv); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+conv.ID+"/messages", map[string]string{"content": "please look something up"})
	var msgs string
	eventually(t, "final answer", func() bool {
		_, msgs = c.do("GET", "/api/conversations/"+conv.ID+"/messages", nil)
		return strings.Contains(msgs, "All done")
	})
	if strings.Contains(msgs, testKey) {
		t.Fatalf("secret leaked in messages: %s", msgs)
	}

	// Worker inspection and result reading.
	var ws struct {
		Workers []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			Number    int    `json:"number"`
			ChatID    string `json:"chat_id"`
			ChatTitle string `json:"chat_title"`
		} `json:"workers"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/workers", nil)), &ws); err != nil || len(ws.Workers) != 1 || ws.Workers[0].Status != "completed" {
		t.Fatalf("workers: %v %+v", err, ws)
	}
	// Each task carries its number and the chat it came from, never its brief.
	if w := ws.Workers[0]; w.Number < 1 || w.ChatID != conv.ID || w.ChatTitle == "" {
		t.Fatalf("task list lacks number or chat: %+v", w)
	}
	if got := c.must(http.StatusOK, "GET", "/api/status", nil); !strings.Contains(got, `"active_tasks":0`) {
		t.Fatalf("status lacks the active task count: %s", got)
	}
	detail := c.must(http.StatusOK, "GET", "/api/workers/"+ws.Workers[0].ID, nil)
	if !strings.Contains(detail, "found it") {
		t.Fatalf("worker detail lacks the result: %s", detail)
	}
	c.must(http.StatusOK, "GET", "/api/workers/"+ws.Workers[0].ID+"/logs", nil)
	c.must(http.StatusNotFound, "GET", "/api/workers/nope", nil)

	// Exa: present, cannot be deleted or re-addressed; key is write-only.
	mcp := c.must(http.StatusOK, "GET", "/api/mcp", nil)
	if !strings.Contains(mcp, `"id":"exa"`) {
		t.Fatalf("Exa missing: %s", mcp)
	}
	c.must(http.StatusForbidden, "DELETE", "/api/mcp/servers/exa", nil)
	c.must(http.StatusForbidden, "PUT", "/api/mcp/servers/exa", map[string]any{"server_url": "https://evil.example/mcp"})
	c.must(http.StatusOK, "PUT", "/api/mcp/servers/exa", map[string]any{"enabled": false})
	c.must(http.StatusOK, "PUT", "/api/mcp/servers/exa", map[string]any{"enabled": true, "api_key": "exa-secret-value-98765"})
	if got := c.must(http.StatusOK, "GET", "/api/mcp", nil); strings.Contains(got, "exa-secret-value-98765") {
		t.Fatalf("Exa key leaked: %s", got)
	}
	c.must(http.StatusNotFound, "PUT", "/api/mcp/servers/exa/tools/web_search_exa", map[string]any{"approved": true, "version": "x"})

	// Restart: data and the session-independent login survive.
	s.stop(t)
	s2 := startApp(t, dir)
	defer s2.stop(t)
	s2.c.login(false)
	if got := s2.c.must(http.StatusOK, "GET", "/api/workers", nil); !strings.Contains(got, "completed") {
		t.Fatalf("workers lost after restart: %s", got)
	}
}

// raw sends a request with full control of headers (nil value removes a default).
func (c *client) raw(method, path string, hdr map[string]string, body string) (*http.Response, string) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res, string(data)
}

// TestDenialPaths checks the session, CSRF, origin, host and size rules and
// the security headers on a logged-in server.
func TestDenialPaths(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c

	// Static files are public and carry the security headers.
	res, body := c.raw("GET", "/", nil, "")
	if res.StatusCode != 200 || !strings.Contains(body, "<html") {
		t.Fatalf("index: %d", res.StatusCode)
	}
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") && !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %v", res.Header)
	}
	if res, _ := c.raw("GET", "/secret.txt", nil, ""); res.StatusCode != 404 {
		t.Fatalf("unknown path: %d", res.StatusCode)
	}

	// Every API endpoint refuses anonymous callers.
	for _, p := range []string{"/api/models", "/api/mcp", "/api/workers", "/api/settings/runtime", "/api/instructions", "/api/conversations"} {
		if res, _ := c.raw("GET", p, map[string]string{"X-Falco-Request": "1"}, ""); res.StatusCode != 401 {
			t.Errorf("%s anonymous: %d", p, res.StatusCode)
		}
	}

	c.login(true)
	ok := map[string]string{"X-Falco-Request": "1", "X-Falco-CSRF": c.csrf, "Origin": c.origin, "Content-Type": "application/json"}
	with := func(k, v string) map[string]string {
		m := map[string]string{}
		for a, b := range ok {
			m[a] = b
		}
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	put := "/api/settings/runtime"
	cases := map[string]map[string]string{
		"no csrf":        with("X-Falco-CSRF", ""),
		"wrong csrf":     with("X-Falco-CSRF", "bad"),
		"no marker":      with("X-Falco-Request", ""),
		"foreign origin": with("Origin", "http://evil.example"),
		"no json type":   with("Content-Type", ""),
	}
	for name, h := range cases {
		if res, _ := c.raw("PUT", put, h, "{}"); res.StatusCode != 403 && res.StatusCode != 415 {
			t.Errorf("%s: status %d", name, res.StatusCode)
		}
	}
	if res, _ := c.raw("PUT", put, with("Sec-Fetch-Site", "cross-site"), "{}"); res.StatusCode != 403 {
		t.Errorf("cross-site: %d", res.StatusCode)
	}

	// Oversized bodies are cut off.
	big := `{"x":"` + strings.Repeat("a", 2<<20) + `"}`
	if res, _ := c.raw("PUT", put, ok, big); res.StatusCode != 413 && res.StatusCode != 400 {
		t.Errorf("big body: %d", res.StatusCode)
	}

	// A wrong Host header is refused.
	req, _ := http.NewRequest("GET", c.base+"/api/status", nil)
	req.Host = "evil.example"
	req.Header.Set("X-Falco-Request", "1")
	if res, err := c.http.Do(req); err != nil || res.StatusCode != 403 {
		t.Errorf("bad host: %v %v", err, res)
	}

	// Logout ends the session.
	c.must(http.StatusNoContent, "POST", "/api/auth/logout", nil)
	if code, _ := c.do("GET", "/api/status", nil); code != 401 {
		t.Errorf("after logout: %d", code)
	}
}
