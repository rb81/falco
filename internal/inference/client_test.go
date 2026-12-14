// These tests run the real bundled plugin and a small misbehaving plugin
// against local HTTP servers, covering the adapter's validation and limits.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"falco/internal/appconfig"
	"falco/internal/bundled"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

const testAPIKey = "sk-test-very-secret-key"

var (
	engineOnce sync.Once
	engine     *pluginrt.WazeroEngine
	engineErr  error
)

// TestMain closes the shared engine after all tests.
func TestMain(m *testing.M) {
	code := m.Run()
	if engine != nil {
		_ = engine.Close(context.Background())
	}
	os.Exit(code)
}

// sharedEngine returns one engine for all tests (creating it is slow).
func sharedEngine(t *testing.T) *pluginrt.WazeroEngine {
	t.Helper()
	engineOnce.Do(func() { engine, engineErr = pluginrt.NewWazeroEngine(context.Background(), pluginrt.WazeroConfig{}) })
	if engineErr != nil {
		t.Fatal(engineErr)
	}
	return engine
}

// env bundles the stores a test needs.
type env struct {
	store  *plugins.Store
	config *appconfig.Store
}

// newEnv opens fresh stores. Key storage is Linux only, so other systems skip.
func newEnv(t *testing.T) *env {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return &env{store: plugins.NewStore(db, sec, skills.New(db)), config: appconfig.NewStore(db)}
}

// compat installs the bundled plugin and an approved instance pointing at baseURL.
func (e *env) compat(t *testing.T, id, baseURL string, withKey bool) *Client {
	t.Helper()
	ctx := context.Background()
	if _, err := e.store.InstallBuiltIn(ctx, bundled.OpenAICompatible); err != nil && !errors.Is(err, plugins.ErrConflict) {
		t.Fatal(err)
	}
	settings := map[string]any{"base_url": baseURL}
	if withKey {
		settings["api_key"] = testAPIKey
	}
	if _, err := e.store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: id, PluginID: "openai-compatible", PluginVersion: "1.1.0", Name: id, Enabled: true, Deletable: true,
		Settings: settings, ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(e.store, sharedEngine(t), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// userRequest is a minimal valid request.
func userRequest(stream bool) Request {
	return Request{
		Model: "m1", MaxOutputTokens: 100, Stream: stream,
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
	}
}

// echoTool is a tool offered in tool-call tests.
func echoTool() Tool {
	return Tool{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)}
}

// TestChatNonStreaming checks the request sent to the provider and the decoded reply.
func TestChatNonStreaming(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,
		"tool_calls":[{"id":"call_1","type":"function","function":{"name":"echo","arguments":"{\"text\":\"x\"}"}}]}}],
		"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL+"/v1", true)

	req := userRequest(false)
	req.Tools = []Tool{echoTool()}
	resp, err := c.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinishReason != FinishToolCalls || len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].ID != "call_1" ||
		resp.Usage.InputTokens != 11 || resp.Usage.OutputTokens != 7 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if auth != "Bearer "+testAPIKey {
		t.Fatalf("provider saw Authorization %q", auth)
	}
	if got["model"] != "m1" || got["stream"] == true {
		t.Fatalf("unexpected body: %v", got)
	}
}

// TestChatStreaming checks deltas, tool-call fragments, usage and a split multibyte character.
func TestChatStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		write := func(s string) { _, _ = io.WriteString(w, s); f.Flush() }
		write(`data: {"choices":[{"delta":{"role":"assistant","content":"Hel"}}]}` + "\n\n")
		line := `data: {"choices":[{"delta":{"content":"lo é","reasoning_content":"think"}}]}` + "\n\n"
		cut := strings.Index(line, "é") + 1 // splits the two-byte character
		write(line[:cut])
		write(line[cut:])
		write(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","type":"function","function":{"name":"echo","arguments":"{\"te"}}]}}]}` + "\n\n")
		write(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"xt\":\"y\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n")
		write(`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}` + "\n\n")
		write("data: [DONE]\n\n")
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, false)

	var events []Event
	ctx := WithStream(context.Background(), func(e Event) { events = append(events, e) })
	req := userRequest(true)
	req.Tools = []Tool{echoTool()}
	resp, err := c.Chat(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "Hello é" || resp.Message.Reasoning != "think" {
		t.Fatalf("unexpected text: %+v", resp.Message)
	}
	call := resp.Message.ToolCalls[0]
	if call.ID != "call_9" || call.Arguments != `{"text":"y"}` || resp.FinishReason != FinishToolCalls {
		t.Fatalf("unexpected call: %+v / %s", call, resp.FinishReason)
	}
	if resp.Usage.InputTokens != 5 || resp.Usage.OutputTokens != 3 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
	var text string
	for _, e := range events {
		if e.Type == EventText {
			text += e.Delta
		}
	}
	if text != "Hello é" {
		t.Fatalf("streamed text %q", text)
	}
}

// TestHTTPErrorMapping checks status codes become *Error with a retry hint.
func TestHTTPErrorMapping(t *testing.T) {
	status := 401
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"nope `+testAPIKey+`"}}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, true)

	for _, tc := range []struct {
		status    int
		code      string
		retryable bool
	}{{401, "auth", false}, {429, "rate_limit", true}, {500, "server_error", true}} {
		status = tc.status
		_, err := c.Chat(context.Background(), userRequest(false))
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != tc.code || perr.Retryable != tc.retryable {
			t.Fatalf("status %d: got %v", tc.status, err)
		}
		if strings.Contains(perr.Message, testAPIKey) {
			t.Fatalf("error message leaks the key: %q", perr.Message)
		}
	}
}

// TestUnsupportedFieldsRejected checks optional fields are refused, never dropped.
func TestUnsupportedFieldsRejected(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer srv.Close()
	e := newEnv(t)
	c := e.compat(t, "p1", srv.URL, false)

	bad := userRequest(false)
	bad.Options = json.RawMessage(`{"not_declared":1}`)
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("undeclared option: %v", err)
	}
	temp := 3.0
	bad = userRequest(false)
	bad.Temperature = &temp
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("temperature range: %v", err)
	}
	// A plugin that declares nothing optional must reject every optional field.
	if _, err := e.store.InstallBuiltIn(context.Background(), badPlugin); err != nil {
		t.Fatal(err)
	}
	b := e.bad(t)
	bad = userRequest(false)
	one := 0.5
	bad.Temperature = &one
	if _, err := b.Chat(context.Background(), bad); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("undeclared temperature: %v", err)
	}
	bad = userRequest(false)
	bad.Options = json.RawMessage(`{}`)
	bad.Options = json.RawMessage(`{"a":1}`)
	if _, err := b.Chat(context.Background(), bad); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("undeclared options: %v", err)
	}
	if calls != 0 {
		t.Fatalf("rejected requests reached the provider %d times", calls)
	}
}

// badPlugin returns whatever its model name asks for, to test output validation.
const badPlugin = `/*
---
id: bad-plugin
name: Bad plugin
version: 1.0.0
adapter: inference
purpose: Test plugin that returns malformed output.
permissions:
  helpers: [log]
  destinations: []
  secret_bindings: []
  raw_secrets: []
settings: []
skill: |
  Test only.
supports: []
capabilities: [tools, streaming]
---
*/
const ok = { message: { content: "hi", tool_calls: [] }, finish_reason: "stop", usage: { input_tokens: 1, output_tokens: 1 } };
export default {
  async chat(input, ctx) {
    const m = input.model;
    if (m === "ok") return ok;
    if (m === "unknown-field") return { ...ok, extra: 1 };
    if (m === "bad-finish") return { ...ok, finish_reason: "weird" };
    if (m === "neg-usage") return { ...ok, usage: { input_tokens: -1, output_tokens: 1 } };
    if (m === "bad-args") return { ...ok, finish_reason: "tool_calls", message: { content: "", tool_calls: [{ id: "c1", name: "echo", arguments: "[1]" }] } };
    if (m === "bad-tool") return { ...ok, finish_reason: "tool_calls", message: { content: "", tool_calls: [{ id: "c1", name: "other", arguments: "{}" }] } };
    if (m === "calls-no-finish") return { ...ok, finish_reason: "tool_calls" };
    if (m === "huge") return { ...ok, message: { content: "x".repeat(1100000), tool_calls: [] } };
    if (m === "error-mixed") return { ...ok, error: { code: "x", message: "y", retryable: false } };
    if (m === "error") return { error: { code: "boom", message: "bad thing", retryable: true } };
    if (m === "mismatch") { ctx.emit({ type: "text", delta: "abc" }); return ok; }
    if (m === "bad-event") { ctx.emit({ type: "tool", delta: "abc" }); return ok; }
    if (m === "non-object") return "text";
    if (m === "tool-ok") return { ...ok, finish_reason: "tool_calls", message: { content: "", tool_calls: [{ id: "", name: "echo", arguments: "{}" }] } };
    throw new Error("unknown test model");
  },
};
`

// bad returns a client for the misbehaving plugin.
func (e *env) bad(t *testing.T) *Client {
	t.Helper()
	if _, err := e.store.InstallBuiltIn(context.Background(), badPlugin); err != nil && !errors.Is(err, plugins.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := e.store.CreateInstance(context.Background(), plugins.CreateInstanceInput{
		ID: "bad", PluginID: "bad-plugin", PluginVersion: "1.0.0", Name: "bad", Enabled: true, Deletable: true,
		Settings: map[string]any{}, ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(e.store, sharedEngine(t), "bad")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestMalformedPluginOutputRejected checks every bad shape is refused.
func TestMalformedPluginOutputRejected(t *testing.T) {
	c := newEnv(t).bad(t)
	run := func(model string, tools bool, stream bool) error {
		req := userRequest(stream)
		req.Model = model
		if tools {
			req.Tools = []Tool{echoTool()}
		}
		_, err := c.Chat(context.Background(), req)
		return err
	}
	if err := run("ok", false, false); err != nil {
		t.Fatalf("control: %v", err)
	}
	for _, m := range []string{"unknown-field", "bad-finish", "neg-usage", "bad-args", "bad-tool", "calls-no-finish", "huge", "error-mixed", "non-object"} {
		if err := run(m, true, false); err == nil {
			t.Fatalf("%s was accepted", m)
		}
	}
	for _, m := range []string{"unknown-field", "bad-finish", "neg-usage", "bad-args", "bad-tool", "calls-no-finish", "error-mixed"} {
		if err := run(m, true, false); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("%s: want ErrInvalidResponse, got %v", m, err)
		}
	}
	if err := run("mismatch", false, true); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("mismatch: %v", err)
	}
	if err := run("mismatch", false, false); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("event on non-stream request: %v", err)
	}
	if err := run("bad-event", false, true); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("bad event: %v", err)
	}
	var perr *Error
	if err := run("error", false, false); !errors.As(err, &perr) || perr.Code != "boom" || !perr.Retryable {
		t.Fatalf("plugin error: %v", err)
	}
	// An empty tool-call ID is replaced by a generated valid one.
	req := userRequest(false)
	req.Model = "tool-ok"
	req.Tools = []Tool{echoTool()}
	resp, err := c.Chat(context.Background(), req)
	if err != nil || !strings.HasPrefix(resp.Message.ToolCalls[0].ID, "falco-call-") {
		t.Fatalf("generated ID: %+v %v", resp, err)
	}
	// Invalid requests never reach the plugin.
	bad := userRequest(false)
	bad.Messages = []Message{{Role: "wizard", Content: "x"}}
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("bad role: %v", err)
	}
	bad = userRequest(false)
	bad.MaxOutputTokens = 0
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("zero max tokens: %v", err)
	}
	bad = userRequest(false)
	bad.Messages[0].Content = strings.Repeat("x", MaxContentBytes+1)
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("oversized content: %v", err)
	}
	bad = userRequest(false)
	bad.Messages[0].Content = strings.Repeat("x", 900<<10) + strings.Repeat("y", 100<<10)
	bad.Messages = append(bad.Messages, bad.Messages[0])
	if _, err := c.Chat(context.Background(), bad); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("oversized request: %v", err)
	}
}

// TestAPIKeyHiddenFromPlugin checks the key is injected by the host only.
func TestAPIKeyHiddenFromPlugin(t *testing.T) {
	e := newEnv(t)
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	c := e.compat(t, "p1", srv.URL, true)
	p, err := c.prepare(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(pluginInput{Settings: p.settings, ConfiguredSecrets: p.secrets, Request: &Request{Model: "m"}})
	if strings.Contains(string(encoded), testAPIKey) {
		t.Fatalf("plugin input contains the key: %s", encoded)
	}
	if len(p.secrets) != 1 || p.secrets[0] != "api_key" {
		t.Fatalf("configured secrets: %v", p.secrets)
	}
	if _, err := c.Chat(context.Background(), userRequest(false)); err != nil {
		t.Fatal(err)
	}
	if seen != "Bearer "+testAPIKey {
		t.Fatalf("provider saw %q", seen)
	}
}

// TestListModels checks the model list and its failure modes.
func TestListModels(t *testing.T) {
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if fail {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"a","context_length":4096},{"id":"b"}]}`)
	}))
	defer srv.Close()
	e := newEnv(t)
	c := e.compat(t, "p1", srv.URL+"/v1", false)
	models, err := c.ListModels(context.Background())
	if err != nil || len(models) != 2 || models[0].ID != "a" || models[0].ContextLength != 4096 {
		t.Fatalf("models %+v err %v", models, err)
	}
	fail = true
	var perr *Error
	if _, err := c.ListModels(context.Background()); !errors.As(err, &perr) || perr.Code != "auth" {
		t.Fatalf("want auth error, got %v", err)
	}
	// The misbehaving plugin has no list_models operation.
	if _, err := e.bad(t).ListModels(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("missing operation: %v", err)
	}
}

// TestCapabilityTest checks Test reports passes and failures per check.
func TestCapabilityTest(t *testing.T) {
	withTool := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"tools"`) {
			if withTool {
				_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"echo","arguments":"{\"text\":\"ping\"}"}}]}}],"usage":{}}`)
			} else {
				_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"sorry"}}],"usage":{}}`)
			}
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}],"usage":{}}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, false)

	res, err := c.Test(context.Background(), "m1", TestOptions{})
	if err != nil || !res.OK || !res.Text.Passed || !res.ToolCall.Passed {
		t.Fatalf("pass case: %+v %v", res, err)
	}
	withTool = false
	res, err = c.Test(context.Background(), "m1", TestOptions{})
	if err != nil || res.OK || !res.Text.Passed || res.ToolCall.Passed {
		t.Fatalf("fail case: %+v %v", res, err)
	}
	srv.Close()
	res, err = c.Test(context.Background(), "m1", TestOptions{})
	if err != nil || res.OK || res.Text.Passed {
		t.Fatalf("unreachable: %+v %v", res, err)
	}
}

// TestUnapprovedInstanceRefused checks an unapproved endpoint cannot be used.
func TestUnapprovedInstanceRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.store.InstallBuiltIn(ctx, bundled.OpenAICompatible); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "plain", PluginID: "openai-compatible", PluginVersion: "1.1.0", Name: "plain", Enabled: true, Deletable: true,
		Settings: map[string]any{"base_url": "http://127.0.0.1:9/v1"}, ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	c, _ := NewClient(e.store, sharedEngine(t), "plain")
	if _, err := c.Chat(ctx, userRequest(false)); !errors.Is(err, plugins.ErrUnapproved) {
		t.Fatalf("want ErrUnapproved, got %v", err)
	}
	if _, err := c.Test(ctx, "m", TestOptions{}); !errors.Is(err, plugins.ErrUnapproved) {
		t.Fatalf("Test: want ErrUnapproved, got %v", err)
	}
}

// TestStructuredOutputPolicy checks that strict tools and a response format
// reach the provider only for models known to accept them, and that a provider
// refusal is retried once without them and remembered.
func TestStructuredOutputPolicy(t *testing.T) {
	var bodies []map[string]any
	reject := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		_, structured := b["response_format"]
		if reject && structured {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"response_format unsupported"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{}"}}]}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL+"/v1", false)

	req := userRequest(false)
	req.Tools = []Tool{{Name: "echo", Description: "e", InputSchema: json.RawMessage(`{"type":"object"}`), Strict: true}}
	req.ResponseFormat = &ResponseFormat{Name: "r", Schema: json.RawMessage(`{"type":"object"}`), Strict: true}

	// Unknown model: nothing structured is sent.
	if _, err := c.chatAdapted(context.Background(), ModelConfig{Model: "m1"}, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := bodies[0]["response_format"]; ok {
		t.Fatal("response_format sent to an unknown model")
	}
	if fn := bodies[0]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any); fn["strict"] != nil {
		t.Fatal("strict sent to an unknown model")
	}

	// Known model: both are sent.
	known := ModelConfig{Model: "m2", Features: Features{StrictTools: true, ResponseFormat: true}}
	if _, err := c.chatAdapted(context.Background(), known, req); err != nil {
		t.Fatal(err)
	}
	last := bodies[len(bodies)-1]
	if last["response_format"] == nil || last["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["strict"] != true {
		t.Fatalf("structured output missing: %v", last)
	}

	// Refused: one retry without it, then remembered.
	reject = true
	refusing := ModelConfig{Model: "m3", Features: known.Features}
	before := len(bodies)
	if _, err := c.chatAdapted(context.Background(), refusing, req); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != before+2 || bodies[len(bodies)-1]["response_format"] != nil {
		t.Fatalf("expected one retry without response_format, got %d calls", len(bodies)-before)
	}
	before = len(bodies)
	if _, err := c.chatAdapted(context.Background(), refusing, req); err != nil || len(bodies) != before+1 {
		t.Fatalf("refusal not remembered: err %v, calls %d", err, len(bodies)-before)
	}
}
