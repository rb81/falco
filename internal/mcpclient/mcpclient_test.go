// These tests run the real bundled mcp plugin against a fake MCP server over
// loopback and check discovery, policy, execution, limits and Exa seeding.
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/bundled"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

var testEngine *pluginrt.WazeroEngine

// TestMain shares one plugin engine across all tests.
func TestMain(m *testing.M) {
	ctx := context.Background()
	e, err := pluginrt.NewWazeroEngine(ctx, pluginrt.WazeroConfig{})
	if err != nil {
		panic(err)
	}
	testEngine = e
	code := m.Run()
	_ = e.Close(ctx)
	os.Exit(code)
}

// fakeServer is a small MCP server supporting the modern and legacy protocols.
type fakeServer struct {
	mu       sync.Mutex
	modern   bool
	sse      bool
	key      string // required x-api-key when non-empty
	pages    [][]map[string]any
	inits    int
	seen     []http.Header
	bodies   []string
	tools    map[string]func(args map[string]any) map[string]any
	badReply string // when set, returned verbatim as the JSON body of tools/list
}

// tool builds a tool definition with a minimal schema.
func tool(name, desc string) map[string]any {
	return map[string]any{"name": name, "description": desc,
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}}
}

// text builds a result with one text block.
func text(s string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}}
}

// ServeHTTP implements the fake server.
func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var msg struct {
		ID     any            `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	buf := make([]byte, 1<<20)
	n, _ := r.Body.Read(buf)
	f.bodies = append(f.bodies, string(buf[:n]))
	f.seen = append(f.seen, r.Header.Clone())
	_ = json.Unmarshal(buf[:n], &msg)
	if f.key != "" && r.Header.Get("x-api-key") != f.key {
		http.Error(w, "nope", 401)
		return
	}
	ver := r.Header.Get("MCP-Protocol-Version")
	if f.modern {
		if ver != "2026-07-28" || r.Header.Get("Mcp-Method") != msg.Method {
			http.Error(w, "bad", 400)
			return
		}
	} else {
		if ver == "2026-07-28" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":-32000,"message":"Bad Request: Unsupported protocol version"},"id":null}`))
			return
		}
		switch msg.Method {
		case "initialize":
			f.inits++
			w.Header().Set("Mcp-Session-Id", "sess-1")
			f.reply(w, msg.ID, map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
			return
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "sess-1" {
			http.Error(w, "no session", 404)
			return
		}
	}
	switch msg.Method {
	case "tools/list":
		idx := 0
		if c, ok := msg.Params["cursor"].(string); ok {
			fmt.Sscanf(c, "p%d", &idx)
		}
		res := map[string]any{"tools": f.pages[idx]}
		if idx+1 < len(f.pages) {
			res["nextCursor"] = fmt.Sprintf("p%d", idx+1)
		}
		if f.badReply != "" {
			f.send(w, f.badReply)
			return
		}
		f.reply(w, msg.ID, res)
	case "tools/call":
		name, _ := msg.Params["name"].(string)
		args, _ := msg.Params["arguments"].(map[string]any)
		if h, ok := f.tools[name]; ok {
			f.reply(w, msg.ID, h(args))
			return
		}
		f.send(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"error":{"code":-32602,"message":"Unknown tool"}}`, msg.ID))
	}
}

// reply sends a JSON-RPC result as JSON or SSE.
func (f *fakeServer) reply(w http.ResponseWriter, id any, result map[string]any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	f.send(w, string(b))
}

// send writes a body as JSON or as an SSE stream with noise events first.
func (f *fakeServer) send(w http.ResponseWriter, body string) {
	if !f.sse {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, ": keepalive\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
}

// fixture bundles stores and a client wired to one fake server.
type fixture struct {
	srv    *fakeServer
	ts     *httptest.Server
	store  *plugins.Store
	policy *toolpolicy.Store
	client *Client
	logs   *logSink
}

// logSink collects plugin log lines.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

// Log records one line.
func (l *logSink) Log(level, msg string, fields json.RawMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+msg+" "+string(fields))
}

// newFixture builds stores, a fake server and an instance named "srv".
func newFixture(t *testing.T, srv *fakeServer, opts Options) *fixture {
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
	store := plugins.NewStore(db, sec, skills.New(db))
	policy := toolpolicy.NewStore(db)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	p, err := store.InstallBuiltIn(ctx, bundled.MCP)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "srv", PluginID: p.ID, PluginVersion: p.Version, Name: "Srv", Enabled: true, Deletable: true,
		Settings: map[string]any{"server_url": ts.URL}, ApprovePermissions: true,
		ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatal(err)
	}
	logs := &logSink{}
	opts.Logger = logs
	return &fixture{srv, ts, store, policy, New(testEngine, store, policy, opts), logs}
}

// approve approves a stored tool by name.
func (f *fixture) approve(t *testing.T, name string) toolpolicy.Tool {
	t.Helper()
	list, err := f.policy.List(context.Background(), "srv")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Tool.Name == name {
			if err := f.policy.Approve(context.Background(), s.Tool); err != nil {
				t.Fatal(err)
			}
			return s.Tool
		}
	}
	t.Fatalf("tool %s not stored", name)
	return toolpolicy.Tool{}
}

// echoTools returns handlers used by most tests.
func echoTools() map[string]func(map[string]any) map[string]any {
	return map[string]func(map[string]any) map[string]any{
		"echo": func(a map[string]any) map[string]any { return text(fmt.Sprint("echo:", a["q"])) },
		"err": func(a map[string]any) map[string]any {
			r := text("boom")
			r["isError"] = true
			return r
		},
		"big": func(a map[string]any) map[string]any { return text(strings.Repeat("é", 100000)) },
		"img": func(a map[string]any) map[string]any {
			return map[string]any{"content": []any{map[string]any{"type": "image", "mimeType": "image/png", "data": "AAAA"}, map[string]any{"type": "text", "text": "cap"}}}
		},
		"auth": func(a map[string]any) map[string]any {
			r := text("web_search_exa error (401): Invalid API key")
			r["isError"] = true
			return r
		},
		"nocontent": func(a map[string]any) map[string]any {
			return map[string]any{"content": []any{map[string]any{"text": "x"}}}
		},
		"slow": func(a map[string]any) map[string]any {
			time.Sleep(1500 * time.Millisecond)
			return text("late")
		},
		"input": func(a map[string]any) map[string]any {
			return map[string]any{"resultType": "input_required", "content": []any{}}
		},
	}
}

// TestDiscoverAllModes checks pagination, JSON/SSE and modern/legacy protocols.
func TestDiscoverAllModes(t *testing.T) {
	for _, modern := range []bool{true, false} {
		for _, sse := range []bool{false, true} {
			t.Run(fmt.Sprintf("modern=%v/sse=%v", modern, sse), func(t *testing.T) {
				srv := &fakeServer{modern: modern, sse: sse, tools: echoTools(),
					pages: [][]map[string]any{{tool("echo", "Echo it"), tool("err", "")}, {tool("big", "Big")}}}
				f := newFixture(t, srv, Options{})
				res, err := f.client.Discover(context.Background(), "srv")
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Tools) != 3 {
					t.Fatalf("got %d tools", len(res.Tools))
				}
				for _, s := range res.Tools {
					if s.Approved {
						t.Fatalf("%s must start denied", s.Tool.Name)
					}
				}
				want := "2025-11-25"
				if modern {
					want = "2026-07-28"
				}
				if res.ProtocolVersion != want {
					t.Fatalf("protocol %q", res.ProtocolVersion)
				}
				if !modern && srv.inits != 1 {
					t.Fatalf("expected one initialize, got %d", srv.inits)
				}
			})
		}
	}
}

// TestExecuteLifecycle covers text, error, truncation, non-text and policy checks.
func TestExecuteLifecycle(t *testing.T) {
	srv := &fakeServer{modern: true, tools: echoTools(),
		pages: [][]map[string]any{{tool("echo", "Echo"), tool("err", ""), tool("big", ""), tool("img", ""), tool("nocontent", ""), tool("input", "")}}}
	f := newFixture(t, srv, Options{MaxResultBytes: 1000})
	ctx := context.Background()
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	echo := f.approve(t, "echo")
	// A denied tool is refused before any request is made.
	list, _ := f.policy.List(ctx, "srv")
	var denied toolpolicy.Tool
	for _, s := range list {
		if s.Tool.Name == "err" {
			denied = s.Tool
		}
	}
	n := len(srv.bodies)
	if _, err := f.client.Execute(ctx, "w1", denied, []byte(`{}`)); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("denied tool: %v", err)
	}
	if len(srv.bodies) != n {
		t.Fatal("denied tool reached the server")
	}
	out, err := f.client.Execute(ctx, "w1", echo, []byte(`{"q":"hi"}`))
	if err != nil || !strings.Contains(out, "echo:hi") || !strings.Contains(out, "untrusted external content") {
		t.Fatalf("echo: %q %v", out, err)
	}
	if _, err := f.client.Execute(ctx, "w1", echo, []byte(`[1]`)); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("bad args: %v", err)
	}
	stale := echo
	stale.Version = "sha256:old"
	if _, err := f.client.Execute(ctx, "w1", stale, []byte(`{}`)); !errors.Is(err, ErrToolChanged) {
		t.Fatalf("stale: %v", err)
	}

	r, err := f.client.CallTool(ctx, "srv", "err", []byte(`{}`))
	if err != nil || !r.IsError || r.Text != "boom" {
		t.Fatalf("err tool: %+v %v", r, err)
	}
	r, err = f.client.CallTool(ctx, "srv", "big", []byte(`{}`))
	if err != nil || !r.Truncated || len(r.Text) > 1000 || len(r.Text)%2 != 0 {
		t.Fatalf("big: len=%d trunc=%v %v", len(r.Text), r.Truncated, err)
	}
	r, err = f.client.CallTool(ctx, "srv", "img", []byte(`{}`))
	if err != nil || r.Text != "cap" || len(r.Omitted) != 1 || r.Omitted[0] != "image (image/png)" {
		t.Fatalf("img: %+v %v", r, err)
	}
	if _, err = f.client.CallTool(ctx, "srv", "nocontent", []byte(`{}`)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("missing type: %v", err)
	}
	if _, err = f.client.CallTool(ctx, "srv", "input", []byte(`{}`)); !errors.Is(err, ErrUnsupportedProtocol) {
		t.Fatalf("input_required: %v", err)
	}
	if _, err = f.client.CallTool(ctx, "srv", "missing", []byte(`{}`)); !errors.Is(err, ErrServer) {
		t.Fatalf("unknown tool: %v", err)
	}
	if _, err = f.client.CallTool(ctx, "srv", "bad name", []byte(`{}`)); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("bad name: %v", err)
	}
}

// TestDiscoveryPolicyAndChanges checks default-deny, approval reset and removal.
func TestDiscoveryPolicyAndChanges(t *testing.T) {
	srv := &fakeServer{modern: true, tools: echoTools(), pages: [][]map[string]any{{tool("echo", "v1"), tool("err", "")}}}
	f := newFixture(t, srv, Options{})
	ctx := context.Background()
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	f.approve(t, "echo")
	idx := NewIndex(f.policy, 0)
	got, err := idx.List(ctx)
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Name != "echo" || got.Entries[0].Description != "v1" {
		t.Fatalf("index: %+v %v", got, err)
	}
	if s, err := idx.Schema(ctx, "srv", "echo"); err != nil || !strings.Contains(string(s), `"properties"`) {
		t.Fatalf("schema: %s %v", s, err)
	}
	if _, err := idx.Schema(ctx, "srv", "err"); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("unapproved schema: %v", err)
	}
	// Re-discovering an identical list keeps approval.
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	if got, _ = idx.List(ctx); len(got.Entries) != 1 {
		t.Fatal("approval lost on identical rediscovery")
	}
	// A changed description resets approval; a removed tool disappears.
	srv.mu.Lock()
	srv.pages = [][]map[string]any{{tool("echo", "v2 now different")}}
	srv.mu.Unlock()
	res, err := f.client.Discover(ctx, "srv")
	if err != nil || len(res.Tools) != 1 || res.Tools[0].Approved {
		t.Fatalf("changed tool must be denied again: %+v %v", res, err)
	}
	if got, _ = idx.List(ctx); len(got.Entries) != 0 {
		t.Fatal("changed tool still advertised")
	}
	// Index budget truncation.
	srv.mu.Lock()
	var many []map[string]any
	for i := 0; i < 20; i++ {
		many = append(many, tool(fmt.Sprintf("t%02d", i), strings.Repeat("d", 100)))
	}
	srv.pages = [][]map[string]any{many}
	srv.mu.Unlock()
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		f.approve(t, fmt.Sprintf("t%02d", i))
	}
	small, _ := NewIndex(f.policy, 300).List(ctx)
	if !small.Truncated || len(small.Entries) == 0 || len(small.Entries) >= 20 {
		t.Fatalf("index budget: %d truncated=%v", len(small.Entries), small.Truncated)
	}
}

// TestMalformedDiscovery checks that bad server data is rejected or skipped.
func TestMalformedDiscovery(t *testing.T) {
	bad := tool("bad name!", "x")
	noSchema := map[string]any{"name": "noschema"}
	huge := tool("huge", "x")
	huge["inputSchema"] = map[string]any{"type": "object", "description": strings.Repeat("a", 40000)}
	srv := &fakeServer{modern: true, pages: [][]map[string]any{{tool("ok", "fine"), bad, noSchema, huge}}}
	f := newFixture(t, srv, Options{})
	ctx := context.Background()
	res, err := f.client.Discover(ctx, "srv")
	if err != nil || len(res.Tools) != 1 || len(res.Rejected) != 3 {
		t.Fatalf("got %+v %v", res, err)
	}
	for _, r := range res.Rejected {
		if strings.Contains(r.Name, "!") {
			t.Fatal("unsafe name echoed")
		}
	}
	srv.mu.Lock()
	srv.pages = [][]map[string]any{{tool("a", ""), tool("a", "")}}
	srv.mu.Unlock()
	if _, err := f.client.Discover(ctx, "srv"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("duplicates: %v", err)
	}
	// The failed run must not have replaced the earlier list.
	if list, _ := f.policy.List(ctx, "srv"); len(list) != 1 || list[0].Tool.Name != "ok" {
		t.Fatalf("partial record: %+v", list)
	}
	srv.mu.Lock()
	srv.badReply = `{"jsonrpc":"2.0","id":1,"result":{"tools":"nope"}}`
	srv.mu.Unlock()
	if _, err := f.client.Discover(ctx, "srv"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("bad list: %v", err)
	}
	srv.mu.Lock()
	srv.badReply = `not json`
	srv.mu.Unlock()
	if _, err := f.client.Discover(ctx, "srv"); err == nil {
		t.Fatal("garbage reply accepted")
	}
}

// TestAuthSecretAndMapping checks key injection, secrecy and auth error mapping.
func TestAuthSecretAndMapping(t *testing.T) {
	const key = "sk-test-secret-123456"
	srv := &fakeServer{modern: true, key: key, tools: echoTools(), pages: [][]map[string]any{{tool("echo", ""), tool("auth", "")}}}
	f := newFixture(t, srv, Options{})
	ctx := context.Background()
	if _, err := f.client.Discover(ctx, "srv"); !errors.Is(err, ErrAuth) {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := f.store.UpdateSettings(ctx, "srv", map[string]any{"server_url": f.ts.URL, "api_key": key}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.CallTool(ctx, "srv", "auth", []byte(`{}`)); !errors.Is(err, ErrAuth) {
		t.Fatalf("auth text: %v", err)
	}
	for _, b := range srv.bodies {
		if strings.Contains(b, key) {
			t.Fatal("key sent in request body")
		}
	}
	if srv.seen[len(srv.seen)-1].Get("x-api-key") != key {
		t.Fatal("key header not sent")
	}
	for _, l := range f.logs.lines {
		if strings.Contains(l, key) {
			t.Fatal("key in logs")
		}
	}
	inst, _ := f.store.GetInstance(ctx, "srv")
	if fmt.Sprint(inst.Settings) == "" || strings.Contains(fmt.Sprint(inst.Settings), key) {
		t.Fatal("key readable from instance settings")
	}
}

// TestTimeoutCancelAndDisabled checks deadlines, cancellation and disabled instances.
func TestTimeoutCancelAndDisabled(t *testing.T) {
	srv := &fakeServer{modern: true, tools: echoTools(), pages: [][]map[string]any{{tool("slow", "")}}}
	f := newFixture(t, srv, Options{CallTimeout: 500 * time.Millisecond})
	ctx := context.Background()
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := f.client.CallTool(ctx, "srv", "slow", []byte(`{}`)); err == nil || time.Since(start) > 2500*time.Millisecond {
		t.Fatalf("timeout not enforced: %v after %v", err, time.Since(start))
	} else if !errors.Is(err, ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := f.client.CallTool(cctx, "srv", "slow", []byte(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err := f.store.SetEnabled(ctx, "srv", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Discover(ctx, "srv"); !errors.Is(err, ErrServerDisabled) {
		t.Fatalf("disabled: %v", err)
	}
}

// TestLegacySessionExpiry checks that an expired session is renewed once.
func TestLegacySessionExpiry(t *testing.T) {
	srv := &fakeServer{tools: echoTools(), pages: [][]map[string]any{{tool("echo", "")}}}
	f := newFixture(t, srv, Options{})
	ctx := context.Background()
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	// Break the cached session id so the server answers 404.
	st := f.client.stateFor("srv")
	_ = st.Set("conn", json.RawMessage(`{"url":"`+f.ts.URL+`","mode":"legacy","version":"2025-11-25","session":"stale"}`))
	if _, err := f.client.CallTool(ctx, "srv", "echo", []byte(`{"q":1}`)); err != nil {
		t.Fatal(err)
	}
	if srv.inits != 2 {
		t.Fatalf("expected re-initialize, inits=%d", srv.inits)
	}
}

// TestLiveExa is a manual smoke test against the real Exa server.
func TestLiveExa(t *testing.T) {
	if os.Getenv("FALCO_LIVE_EXA") == "" {
		t.Skip("set FALCO_LIVE_EXA=1 to run")
	}
	f := newFixture(t, &fakeServer{}, Options{})
	ctx := context.Background()
	cat, err := bundled.NewCatalog(f.store)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := f.client.Discover(ctx, "exa")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Tools {
		t.Logf("tool %s approved=%v", s.Tool.Name, s.Approved)
	}
	r, err := f.client.CallTool(ctx, "exa", "web_search_exa",
		[]byte(`{"query":"Model Context Protocol specification","objective":"find the MCP spec","numResults":2}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("protocol=%s error=%v truncated=%v text=%.200q", res.ProtocolVersion, r.IsError, r.Truncated, r.Text)
}

// TestCustomHeaders checks that a pasted configuration's headers reach the
// server: a plain value as it is, and a secret reference injected by the core
// into the bound header with its prefix — the value never passing through the
// plugin. A configuration whose secret is missing fails closed.
func TestCustomHeaders(t *testing.T) {
	srv := &fakeServer{modern: true, tools: echoTools(), pages: [][]map[string]any{{tool("echo", "Echo it")}}}
	f := newFixture(t, srv, Options{})
	ctx := context.Background()
	headers := `[{"header":"x-team","value":"blue"},{"header":"authorization","secret":"input_pat","prefix":"Bearer ","label":"Token"}]`
	inst, err := f.store.GetInstance(ctx, "srv")
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"server_url": inst.Settings["server_url"], "mcp_headers": headers}
	if _, err := f.store.UpdateSettings(ctx, "srv", settings, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetInstanceSecrets(ctx, "srv", map[string]string{"input_pat": "sekret"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Discover(ctx, "srv"); err != nil {
		t.Fatal(err)
	}
	var got http.Header
	for _, h := range srv.seen {
		if h.Get("Mcp-Method") == "tools/list" {
			got = h
		}
	}
	if got == nil {
		t.Fatal("no tools/list request recorded")
	}
	if got.Get("X-Team") != "blue" {
		t.Errorf("plain custom header missing: %v", got)
	}
	if got.Get("Authorization") != "Bearer sekret" {
		t.Errorf("secret header not injected with its prefix: %q", got.Get("Authorization"))
	}
	// The plugin never sees the value: not in its settings, not in its logs.
	for _, line := range f.logs.lines {
		if strings.Contains(line, "sekret") {
			t.Errorf("secret value reached the plugin log: %q", line)
		}
	}
	// Without the stored secret the same configuration fails closed.
	if err := f.store.SetInstanceSecrets(ctx, "srv", nil, []string{"input_pat"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Discover(ctx, "srv"); err == nil {
		t.Fatal("expected discovery to fail while the secret is missing")
	}
}
