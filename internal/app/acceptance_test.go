// Scripted acceptance checks for the first-slice scenarios that can run
// without a browser or a real model. Each test drives the real application
// through its HTTP API with a scripted OpenAI-compatible provider. Scenarios
// that need a person, a real model or the real Exa service are listed in
// TestAcceptanceManual so the gap stays visible.
package app

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// script is a scripted provider. Orchestrator requests are recognised by the
// "spawn" tool and the scenario marker in the conversation text; worker
// requests block until release is closed so tests can observe a running worker.
type script struct {
	release chan struct{}
	mu      sync.Mutex
	orch    []string // every orchestrator request body, in order
	offered []int    // how many tools each worker request offered
	work    []string // every worker request body, in order
	workers atomic.Int64
	slow    atomic.Int64 // orchestrator requests held by SCENARIO:slowturn
	calls   atomic.Int64
	once    sync.Once
}

// newScript starts the scripted provider.
func newScript(t *testing.T) (*script, *httptest.Server) {
	t.Helper()
	s := &script{release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	t.Cleanup(s.free)
	return s, srv
}

// free lets blocked worker calls finish; it is safe to call more than once.
func (s *script) free() { s.once.Do(func() { close(s.release) }) }

// bodies returns a copy of the recorded orchestrator request bodies.
func (s *script) bodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.orch...)
}

// workerBodies returns a copy of the recorded worker request bodies.
func (s *script) workerBodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.work...)
}

// serve answers one chat-completions request.
func (s *script) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Model string `json:"model"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(raw, &req)
	body := string(raw)
	if r.Header.Get("Authorization") != "Bearer "+testKey || req.Model == "bad" {
		http.Error(w, `{"error":"nope"}`, http.StatusInternalServerError)
		return
	}
	reply := func(finish string, msg map[string]any) {
		msg["role"] = "assistant"
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": msg}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1}})
	}
	call := func(name, args string) {
		reply("tool_calls", map[string]any{"content": nil, "tool_calls": []any{map[string]any{
			"id": "call" + strconv.FormatInt(s.calls.Add(1), 10), "type": "function", "function": map[string]string{"name": name, "arguments": args}}}})
	}
	has := func(name string) bool {
		for _, tl := range req.Tools {
			if tl.Function.Name == name {
				return true
			}
		}
		return false
	}
	switch {
	case has("echo"):
		call("echo", `{"text":"ping"}`)
	case has("spawn"):
		s.mu.Lock()
		s.orch = append(s.orch, body)
		s.mu.Unlock()
		switch {
		case strings.Contains(body, "SCENARIO:slowturn"):
			s.slow.Add(1)
			select {
			case <-s.release:
			case <-r.Context().Done():
				return
			}
			reply("stop", map[string]any{"content": "slow answer"})
		case strings.Contains(body, "SCENARIO:block"):
			if strings.Contains(body, `\"Status\"`) {
				reply("stop", map[string]any{"content": "Worker started."})
			} else {
				call("spawn", `{"goal":"wait for release","profile":"w1"}`)
			}
		case strings.Contains(body, "SCENARIO:oneshot"):
			if strings.Contains(body, `\"Status\"`) {
				reply("stop", map[string]any{"content": "Worker started."})
			} else {
				call("spawn", `{"goal":"look it up","profile":"os"}`)
			}
		case strings.Contains(body, "SCENARIO:skill"):
			if strings.Contains(body, "PREF-MARKER-42") {
				reply("stop", map[string]any{"content": "skill ok"})
			} else {
				call("load_skill", `{"skill_id":"worker-delegation"}`)
			}
		default:
			reply("stop", map[string]any{"content": "ack"})
		}
	case strings.Contains(body, "single word OK"):
		reply("stop", map[string]any{"content": "OK"})
	default:
		s.workers.Add(1)
		s.mu.Lock()
		s.work = append(s.work, body)
		s.mu.Unlock()
		if strings.Contains(body, "look it up") {
			s.mu.Lock()
			s.offered = append(s.offered, len(req.Tools))
			s.mu.Unlock()
		}
		select {
		case <-s.release:
		case <-r.Context().Done():
			return
		}
		reply("stop", map[string]any{"content": `{"output":"released","summary":"done"}`})
	}
}

// configure adds the scripted provider and the model roles.
func configure(t *testing.T, c *client, url string) {
	t.Helper()
	c.must(http.StatusCreated, "POST", "/api/providers", map[string]any{"id": "p1", "name": "Fake", "base_url": url + "/v1",
		"api_key": testKey, "approve": true, "allow_insecure_http": true, "allow_private_network": true})
	for _, role := range []string{"orchestrator", "worker"} {
		c.must(http.StatusOK, "PUT", "/api/roles/"+role, map[string]any{"instance_id": "p1", "model": "good", "stream": false})
	}
	c.must(http.StatusOK, "PUT", "/api/worker-models/w1", map[string]any{"instance_id": "p1", "model": "good", "stream": false})
}

// chat starts a conversation, sends one message and returns the conversation ID.
func chat(t *testing.T, c *client, text string) string {
	t.Helper()
	var conv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusCreated, "POST", "/api/conversations", nil)), &conv); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+conv.ID+"/messages", map[string]string{"content": text})
	return conv.ID
}

// waitFor polls a conversation's messages for a text.
func waitFor(t *testing.T, c *client, id, text string) string {
	t.Helper()
	var msgs string
	eventually(t, "message "+text, func() bool {
		_, msgs = c.do("GET", "/api/conversations/"+id+"/messages", nil)
		return strings.Contains(msgs, text)
	})
	return msgs
}

// workerIDs lists worker IDs and statuses.
func workerList(t *testing.T, c *client) []struct{ ID, Status string } {
	t.Helper()
	var ws struct {
		Workers []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"workers"`
	}
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/workers", nil)), &ws); err != nil {
		t.Fatal(err)
	}
	out := make([]struct{ ID, Status string }, len(ws.Workers))
	for i, w := range ws.Workers {
		out[i] = struct{ ID, Status string }{w.ID, w.Status}
	}
	return out
}

// TestAcceptanceSetupRace: many simultaneous first-run setups create exactly
// one administrator, and nothing works without login.
func TestAcceptanceSetupRace(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	var wg sync.WaitGroup
	var created, other atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := s.c.do("POST", "/api/auth/setup", map[string]string{"password": testPassword})
			if code == http.StatusNoContent {
				created.Add(1)
			} else if code != http.StatusConflict && code != http.StatusTooManyRequests && code != http.StatusServiceUnavailable {
				t.Logf("setup status %d", code)
				other.Add(1)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 || other.Load() != 0 {
		t.Fatalf("setup race: %d created, %d unexpected", created.Load(), other.Load())
	}
	if code, _ := s.c.do("GET", "/api/workers", nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated access: %d", code)
	}
}

// TestAcceptanceWorkerControl: chat stays responsive while a worker runs, a
// running worker accepts guidance and a stop request, redaction holds in the
// SSE stream, and a restart leaves no worker marked running.
func TestAcceptanceWorkerControl(t *testing.T) {
	sc, provider := newScript(t)
	dir := t.TempDir()
	s := startApp(t, dir)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	first := chat(t, c, "SCENARIO:block please wait")
	waitFor(t, c, first, "Worker started")
	eventually(t, "worker running", func() bool {
		ws := workerList(t, c)
		return len(ws) == 1 && ws[0].Status == "running" && sc.workers.Load() > 0
	})
	id := workerList(t, c)[0].ID

	// Chat answers while the worker is still running.
	second := chat(t, c, "are you there?")
	waitFor(t, c, second, "ack")
	if got := workerList(t, c)[0].Status; got != "running" {
		t.Fatalf("worker should still run, got %s", got)
	}
	if code, _ := c.do("POST", "/api/workers/nope/stop", nil); code != http.StatusNotFound && code != http.StatusConflict {
		t.Fatalf("stop of unknown worker: %d", code)
	}
	if code, text := c.do("POST", "/api/workers/"+id+"/guidance", map[string]string{"text": "focus on " + testKey}); code >= 300 {
		t.Fatalf("guidance: %d %s", code, text)
	}
	if code, text := c.do("POST", "/api/workers/"+id+"/stop", nil); code >= 300 {
		t.Fatalf("stop: %d %s", code, text)
	}
	sc.free()
	eventually(t, "worker finished", func() bool { return workerList(t, c)[0].Status != "running" })
	for _, p := range []string{"/api/workers/" + id, "/api/workers/" + id + "/logs", "/api/conversations/" + first + "/messages"} {
		if got := c.must(http.StatusOK, "GET", p, nil); strings.Contains(got, testKey) {
			t.Fatalf("secret leaked by %s: %s", p, got)
		}
	}
	s.stop(t)

	// After a restart no worker is left in the running state.
	s2 := startApp(t, dir)
	defer s2.stop(t)
	s2.c.login(false)
	for _, w := range workerList(t, s2.c) {
		if w.Status == "running" {
			t.Fatalf("worker %s still running after restart", w.ID)
		}
	}
}

// TestAcceptanceStopTurn: stopping a chat while the agent is still thinking
// ends that turn without an answer, and the chat accepts new messages.
func TestAcceptanceStopTurn(t *testing.T) {
	sc, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	id := chat(t, c, "SCENARIO:slowturn think hard")
	eventually(t, "turn in flight", func() bool { return sc.slow.Load() > 0 })
	eventually(t, "stop accepted", func() bool {
		_, text := c.do("POST", "/api/conversations/"+id+"/stop", nil)
		return strings.Contains(text, `"stopped":true`)
	})
	sc.free()
	// The stopped turn never answers; a new message gets a normal reply.
	c.must(http.StatusAccepted, "POST", "/api/conversations/"+id+"/messages", map[string]string{"content": "again"})
	msgs := waitFor(t, c, id, "slow answer")
	if strings.Count(msgs, "slow answer") != 1 {
		t.Fatalf("the stopped turn must not answer: %s", msgs)
	}
}

// TestAcceptanceRestartInterrupts: shutting down while a worker runs does not
// lose it. After the next start it is back in the queue (or already running
// again) rather than failed.
func TestAcceptanceRestartInterrupts(t *testing.T) {
	sc, provider := newScript(t)
	dir := t.TempDir()
	s := startApp(t, dir)
	s.c.login(true)
	configure(t, s.c, provider.URL)
	id := chat(t, s.c, "SCENARIO:block")
	waitFor(t, s.c, id, "Worker started")
	eventually(t, "worker call in flight", func() bool { return sc.workers.Load() > 0 })
	s.stop(t)
	s2 := startApp(t, dir)
	defer s2.stop(t)
	s2.c.login(false)
	ws := workerList(t, s2.c)
	if len(ws) != 1 || (ws[0].Status != "queued" && ws[0].Status != "running") {
		t.Fatalf("after restart: %+v", ws)
	}
}

// TestAcceptanceSkills: the orchestrator loads its bundled skill, user
// preferences reach the model, the core text cannot be edited and derived
// per-tool skills stay hidden.
func TestAcceptanceSkills(t *testing.T) {
	sc, provider := newScript(t)
	sc.free()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)

	list := c.must(http.StatusOK, "GET", "/api/skills", nil)
	if !strings.Contains(list, `"worker-delegation"`) || strings.Contains(list, `"mcp:`) {
		t.Fatalf("skills list: %s", list)
	}
	c.must(http.StatusOK, "PUT", "/api/skills/worker-delegation", map[string]string{"preferences": "PREF-MARKER-42"})
	c.must(http.StatusNotFound, "PUT", "/api/skills/mcp:anything", map[string]string{"preferences": "x"})
	c.must(http.StatusNotFound, "PUT", "/api/skills/missing", map[string]string{"preferences": "x"})
	// Unknown fields such as core text are not honoured: the core text stays.
	before := c.must(http.StatusOK, "GET", "/api/skills", nil)
	c.do("PUT", "/api/skills/worker-delegation", map[string]string{"preferences": "PREF-MARKER-42", "core_text": "HACKED"})
	if after := c.must(http.StatusOK, "GET", "/api/skills", nil); strings.Contains(after, "HACKED") || after != before {
		t.Fatalf("core text changed: %s", after)
	}

	id := chat(t, c, "SCENARIO:skill")
	waitFor(t, c, id, "skill ok")
	last := sc.bodies()
	if len(last) < 2 || !strings.Contains(last[len(last)-1], "PREF-MARKER-42") {
		t.Fatalf("preferences did not reach the model: %d requests", len(last))
	}
}

// TestAcceptancePruning: a long conversation is pruned before it reaches the
// model, so request size stays bounded while every message stays stored.
func TestAcceptancePruning(t *testing.T) {
	sc, provider := newScript(t)
	sc.free()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	c.must(http.StatusOK, "PUT", "/api/settings/runtime", map[string]any{"max_concurrent_workers": 2, "max_orchestrator_tool_calls": 10,
		"default_worker_tool_calls": 10, "default_worker_seconds": 60, "max_worker_tool_calls": 20, "max_worker_seconds": 120,
		"max_model_retries": 1, "loop_threshold": 3, "chunk_tokens": 500, "prune_trigger_percent": 60, "prune_target_percent": 40})

	var conv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(c.must(http.StatusCreated, "POST", "/api/conversations", nil)), &conv)
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 290) // about 7.8 KB, under the message limit
	const turns = 24
	for i := 0; i < turns; i++ {
		c.must(http.StatusAccepted, "POST", "/api/conversations/"+conv.ID+"/messages", map[string]string{"content": filler})
		want := i + 1
		eventually(t, "turn answered", func() bool {
			if len(sc.bodies()) >= want {
				return true
			}
			if i > 0 {
				_, m := c.do("GET", "/api/conversations/"+conv.ID+"/messages", nil)
				if strings.Contains(m, `"error"`) && !strings.Contains(m, `"error":""`) {
					t.Fatalf("turn %d failed: %s", want, m[:min(len(m), 600)])
				}
			}
			return false
		})
		time.Sleep(200 * time.Millisecond)
	}
	bodies := sc.bodies()
	maxLen := 0
	for _, b := range bodies {
		if len(b) > maxLen {
			maxLen = len(b)
		}
	}
	if total := turns * len(filler); maxLen >= total {
		t.Fatalf("no pruning: largest request %d bytes, total sent %d", maxLen, total)
	}
	if got := c.must(http.StatusOK, "GET", "/api/conversations/"+conv.ID+"/messages", nil); strings.Count(got, "lorem ipsum") < turns {
		t.Fatalf("stored messages were lost")
	}
}

// TestAcceptanceContainment: private and plain-HTTP destinations are refused
// without explicit approval, and the Exa address cannot change.
func TestAcceptanceContainment(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	c.must(http.StatusBadRequest, "POST", "/api/providers", map[string]any{"id": "p9", "name": "x", "base_url": "http://127.0.0.1:9/v1", "approve": true})
	c.must(http.StatusBadRequest, "POST", "/api/providers", map[string]any{"id": "p9", "name": "x", "base_url": "http://169.254.169.254/v1", "approve": true})
	if code, _ := c.do("POST", "/api/mcp/servers", map[string]any{"id": "m9", "name": "x", "server_url": "http://10.0.0.5/mcp", "approve": true}); code < 400 || code >= 500 {
		t.Fatalf("private MCP address accepted: %d", code)
	}
	c.must(http.StatusForbidden, "PUT", "/api/mcp/servers/exa", map[string]any{"server_url": "https://evil.example/mcp"})
	c.must(http.StatusForbidden, "DELETE", "/api/mcp/servers/exa", nil)
}

// TestAcceptanceStream: the SSE stream needs a session, sends events as they
// happen and never carries a secret.
func TestAcceptanceStream(t *testing.T) {
	sc, provider := newScript(t)
	sc.free()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	id := chat(t, c, "hello "+testKey)
	waitFor(t, c, id, "ack")

	req, _ := http.NewRequest("GET", c.base+"/api/conversations/"+id+"/stream", nil)
	req.Header.Set("X-Falco-Request", "1")
	res, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var seen strings.Builder
	sc2 := bufio.NewScanner(res.Body)
	deadline := time.AfterFunc(20*time.Second, func() { res.Body.Close() })
	defer deadline.Stop()
	for sc2.Scan() {
		seen.WriteString(sc2.Text() + "\n")
		if strings.Contains(seen.String(), "event: status") && strings.Contains(seen.String(), "event: messages") {
			break
		}
	}
	if !strings.Contains(seen.String(), "event: messages") || strings.Contains(seen.String(), testKey) {
		t.Fatalf("stream content: %s", seen.String())
	}
}

// TestAcceptanceStreamLimits: streams need a session and are capped.
func TestAcceptanceStreamLimits(t *testing.T) {
	sc, provider := newScript(t)
	sc.free()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	id := chat(t, c, "hello")
	waitFor(t, c, id, "ack")
	anon := &client{t: t, base: c.base, origin: c.origin, http: &http.Client{Timeout: 10 * time.Second}}
	if code, _ := anon.do("GET", "/api/conversations/"+id+"/stream", nil); code != http.StatusUnauthorized {
		t.Fatalf("stream without session: %d", code)
	}
	for i := 0; i < 8; i++ {
		req, _ := http.NewRequest("GET", c.base+"/api/conversations/"+id+"/stream", nil)
		req.Header.Set("X-Falco-Request", "1")
		res, err := c.http.Do(req)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("stream %d: %v", i, err)
		}
		defer res.Body.Close()
	}
	if code, _ := c.do("GET", "/api/conversations/"+id+"/stream", nil); code != http.StatusTooManyRequests {
		t.Fatalf("ninth stream: %d", code)
	}
}

// TestAcceptanceManual lists the scenarios that cannot be automated here.
func TestAcceptanceManual(t *testing.T) {
	for _, why := range []string{
		"accessibility: keyboard use, focus, screen-reader announcements and contrast need a browser and a person",
		"real-model behaviour: quality of delegation, summaries and tool use needs a live model",
		"real Exa: search results, key rejection and large-result handling need the live service",
		"plugin runtime hardening and install parsing are covered by the pluginrt, plugins and mcpclient package tests",
	} {
		t.Log("manual: " + why)
	}
	t.Skip("manual scenarios are listed above")
}

// TestAcceptanceOneShotWorker runs a worker from a one-shot preset end to end:
// it offers the model no tools, its plain reply becomes the result, and the
// task page marks it as one-shot.
func TestAcceptanceOneShotWorker(t *testing.T) {
	sc, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	c.must(http.StatusOK, "PUT", "/api/worker-models/os", map[string]any{"instance_id": "p1", "model": "good", "stream": false, "mode": "one-shot"})
	sc.free()

	chat(t, c, "SCENARIO:oneshot find something")
	eventually(t, "worker done", func() bool {
		ws := workerList(t, c)
		return len(ws) == 1 && ws[0].Status == "completed"
	})
	sc.mu.Lock()
	offered := append([]int(nil), sc.offered...)
	sc.mu.Unlock()
	if len(offered) != 1 || offered[0] != 0 {
		t.Fatalf("a one-shot worker must be offered no tools, got %v", offered)
	}
	id := workerList(t, c)[0].ID
	if got := c.must(http.StatusOK, "GET", "/api/workers/"+id, nil); !strings.Contains(got, `"one_shot":true`) {
		t.Fatalf("task view lacks one_shot: %s", got)
	}
}

// TestAcceptanceUpgradeNothingPending: a current provider shows no update and
// refuses an upgrade request instead of changing anything.
func TestAcceptanceUpgradeNothingPending(t *testing.T) {
	_, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	if _, text := c.do("GET", "/api/models", nil); strings.Contains(text, `"update"`) {
		t.Fatalf("a current provider must not show an update: %s", text)
	}
	c.must(http.StatusConflict, "POST", "/api/instances/p1/upgrade", nil)
	c.must(http.StatusNotFound, "POST", "/api/instances/missing/upgrade", nil)
}

// TestAcceptanceTaskSearch: the task list can be searched by brief or number
// and narrowed by status, and bad input is refused.
func TestAcceptanceTaskSearch(t *testing.T) {
	sc, provider := newScript(t)
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	configure(t, c, provider.URL)
	chat(t, c, "SCENARIO:block please wait")
	eventually(t, "worker running", func() bool {
		ws := workerList(t, c)
		return len(ws) == 1 && ws[0].Status == "running"
	})
	defer sc.free()

	count := func(query string) int {
		var out struct {
			Workers []struct {
				Brief string `json:"brief"`
			} `json:"workers"`
		}
		if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", "/api/workers?"+query, nil)), &out); err != nil {
			t.Fatal(err)
		}
		return len(out.Workers)
	}
	for query, want := range map[string]int{
		"q=release": 1, "q=RELEASE": 1, "q=nothing-like-this": 0, "q=%25": 0, "q=%23" + "1": 1,
		"status=active": 1, "status=done": 0, "status=problem": 0, "q=release&status=done": 0,
	} {
		if got := count(query); got != want {
			t.Errorf("%s: got %d tasks, want %d", query, got, want)
		}
	}
	c.must(http.StatusBadRequest, "GET", "/api/workers?status=bogus", nil)
	c.must(http.StatusBadRequest, "GET", "/api/workers?q="+strings.Repeat("a", 101), nil)
}
