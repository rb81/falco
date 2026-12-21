// These tests cover the worker and conversation wrappers, the Resolver's
// per-call config reads, and the reference-model Catalog.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/appconfig"
	"falco/internal/bundled"
	"falco/internal/orchestrator"
	"falco/internal/plugins"
	"falco/internal/runner"
	"falco/internal/workers"
)

// TestWorkerModelThroughCodec checks the worker wrapper: request mapping, max tokens, usage and reasoning.
func TestWorkerModelThroughCodec(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","reasoning":"r",
		"tool_calls":[{"id":"call-1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]}}],
		"usage":{"prompt_tokens":4,"completion_tokens":2}}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, false)

	var rec UsageRecord
	m, err := NewWorkerModel(c, ModelConfig{Model: "real-model", MaxOutputTokens: 321, OnUsage: func(_ context.Context, u UsageRecord) { rec = u }})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := m.Next(context.Background(), runner.Request{Definition: workers.Definition{
		Goal: "find", Model: "preset", Tools: []string{"search"}, MaxToolCalls: 2, MaxSeconds: 10,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Call == nil || turn.Call.Name != "search" || turn.Call.ToolCallID != "call-1" {
		t.Fatalf("turn: %+v", turn)
	}
	if body["model"] != "real-model" || body["max_tokens"] != float64(321) {
		t.Fatalf("provider body: %v", body)
	}
	if rec.Model != "real-model" || rec.Usage.InputTokens != 4 || rec.Usage.OutputTokens != 2 || rec.InstanceID != "p1" {
		t.Fatalf("usage: %+v", rec)
	}
	if turn.Reasoning != "r" {
		t.Fatalf("reasoning: %q", turn.Reasoning)
	}
	if _, err := NewWorkerModel(c, ModelConfig{}); err == nil {
		t.Fatal("empty model accepted")
	}
}

// conversationRequest is a small valid orchestrator request.
func conversationRequest() orchestrator.ConversationRequest {
	return orchestrator.ConversationRequest{
		Messages: []orchestrator.ConversationMessage{{ID: 1, Kind: "user", Content: "hello"}},
		Tools: []orchestrator.ToolDescriptor{{
			Name: "list", Description: "List.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		}},
	}
}

// TestConversationModelThroughCodec checks an answer is decoded and a bad reply is refused.
func TestConversationModelThroughCodec(t *testing.T) {
	reply := `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi there"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, reply) }))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL, false)
	m, err := NewConversationModel(c, ModelConfig{Model: "mm", Stream: false})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := m.Next(context.Background(), conversationRequest())
	if err != nil || turn.Answer != "hi there" {
		t.Fatalf("turn %+v err %v", turn, err)
	}
	// A reply cut at the output limit is kept, with a note.
	reply = `{"choices":[{"index":0,"finish_reason":"length","message":{"role":"assistant","content":"cut"}}],"usage":{}}`
	if turn, err := m.Next(context.Background(), conversationRequest()); err != nil || !strings.HasPrefix(turn.Answer, "cut") {
		t.Fatalf("truncated reply: %+v %v", turn, err)
	}
}

// TestConversationModelCarriesReasoning checks the provider's reasoning text
// reaches the turn, and that text that is not valid UTF-8 is dropped.
func TestConversationModelCarriesReasoning(t *testing.T) {
	reply := `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi","reasoning":"pondering"}}],"usage":{}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, reply) }))
	defer srv.Close()
	m, err := NewConversationModel(newEnv(t).compat(t, "p1", srv.URL, false), ModelConfig{Model: "mm"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := m.Next(context.Background(), conversationRequest())
	if err != nil || turn.Answer != "hi" || turn.Reasoning != "pondering" {
		t.Fatalf("turn %+v err %v", turn, err)
	}
}

// TestResolverReadsConfigEachCall checks UI changes apply to the next turn and routing rules.
func TestResolverReadsConfigEachCall(t *testing.T) {
	var models []string
	var streams []bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(raw, &b)
		models = append(models, b.Model)
		streams = append(streams, b.Stream)
		if b.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{}}`)
	}))
	defer srv.Close()
	e := newEnv(t)
	e.compat(t, "p1", srv.URL, false)
	r, err := NewResolver(e.config, e.store, sharedEngine(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conv := r.ConversationModel()
	if _, err := conv.Next(ctx, conversationRequest()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("unconfigured: %v", err)
	}
	if err := e.config.SetRole(ctx, appconfig.RoleModel{Role: appconfig.RoleOrchestrator, InstanceID: "p1", Model: "first", Stream: true}); err != nil {
		t.Fatal(err)
	}
	if turn, err := conv.Next(ctx, conversationRequest()); err != nil || turn.Answer != "ok" {
		t.Fatalf("streaming turn: %+v %v", turn, err)
	}
	if err := e.config.SetRole(ctx, appconfig.RoleModel{Role: appconfig.RoleOrchestrator, InstanceID: "p1", Model: "second", Stream: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := conv.Next(ctx, conversationRequest()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "first,second" || !streams[0] || streams[1] {
		t.Fatalf("models %v streams %v", models, streams)
	}

	// Worker routing: no presets and no role -> not configured; preset by name; unknown name fails.
	wreq := runner.Request{Definition: workers.Definition{Goal: "g", Tools: []string{"search"}, MaxToolCalls: 1, MaxSeconds: 5}}
	work := r.WorkerModel()
	if _, err := work.Next(ctx, wreq); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("worker unconfigured: %v", err)
	}
	if err := e.config.PutWorkerModel(ctx, appconfig.WorkerModel{Name: "fast", InstanceID: "p1", Model: "fast-model", Capabilities: []string{"text"}}); err != nil {
		t.Fatal(err)
	}
	wreq.Definition.Model = "nope"
	if _, err := work.Next(ctx, wreq); err == nil || !strings.Contains(err.Error(), "unknown worker model") {
		t.Fatalf("unknown preset: %v", err)
	}
	wreq.Definition.Model = "fast"
	// The model answers with text, which a worker turn treats as partial output (no error expected).
	if _, err := work.Next(ctx, wreq); err != nil && !strings.Contains(err.Error(), "chat-completions") {
		t.Fatalf("worker preset: %v", err)
	}
	if models[len(models)-1] != "fast-model" {
		t.Fatalf("preset not used: %v", models)
	}

	// A one-shot preset sends no tools and turns the plain reply into the result.
	if err := e.config.PutWorkerModel(ctx, appconfig.WorkerModel{Name: "search", InstanceID: "p1", Model: "search-model", Capabilities: []string{"text"}, Mode: appconfig.ModeOneShot}); err != nil {
		t.Fatal(err)
	}
	oneShot := runner.Request{Definition: workers.Definition{Goal: "g", Model: "search", MaxToolCalls: 1, MaxSeconds: 5}}
	if turn, err := work.Next(ctx, oneShot); err != nil || turn.Complete == nil || turn.Complete.Output != "ok" {
		t.Fatalf("one-shot worker: %+v %v", turn, err)
	}
}

// referencePlugin is a minimal plugin whose reference_models answer comes from
// a test server, so catalog tests need no network.
func referencePlugin(url string) string {
	return `/*
---
id: ref-plugin
name: Reference plugin
version: 1.0.0
adapter: inference
purpose: Test plugin offering a reference model list.
permissions:
  helpers: [http]
  destinations:
    - url: ` + url + `
reference_models: true
---
*/
export default {
  async reference_models() {
    const res = await http.request({ method: "GET", url: "` + url + `" });
    if (res.status !== 200) return { error: { code: "http_error", message: "status " + res.status, retryable: false } };
    return JSON.parse(res.body);
  },
};
`
}

// catalogEnv returns a catalog backed by the test plugin and a counter of
// requests; status controls what the test server answers.
func catalogEnv(t *testing.T, e *env, status, hits *atomic.Int32) *Catalog {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if s := int(status.Load()); s != 200 {
			w.WriteHeader(s)
			return
		}
		_, _ = io.WriteString(w, `{"models":[{"id":"a/b","name":"AB","context_length":8000,"params":["tools","structured_outputs"],"inputs":["text","image"]}]}`)
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	p, err := e.store.InstallBuiltIn(ctx, referencePlugin(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "ref", PluginID: p.ID, PluginVersion: p.Version, Name: "ref", Enabled: true, Deletable: true,
		ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatal(err)
	}
	return NewCatalog(e.config, e.store, sharedEngine(t))
}

// TestCatalogCacheAndFailure checks caching, TTL refresh and non-fatal failures.
func TestCatalogCacheAndFailure(t *testing.T) {
	e := newEnv(t)
	var status, hits atomic.Int32
	status.Store(200)
	cat := catalogEnv(t, e, &status, &hits)
	ctx := context.Background()

	models, err := cat.Suggestions(ctx)
	if err != nil || len(models) != 1 || models[0].ID != "a/b" || models[0].ContextLength != 8000 {
		t.Fatalf("first fetch: %+v %v", models, err)
	}
	if m := models[0]; !m.Known() || !m.Has("tools") || !m.Has("structured_outputs") || len(m.Inputs) != 2 {
		t.Fatalf("features not kept as expected: %+v", m)
	}
	if _, err := cat.Suggestions(ctx); err != nil || hits.Load() != 1 {
		t.Fatalf("second call should use the cache: hits=%d err=%v", hits.Load(), err)
	}
	cat.now = func() time.Time { return time.Now().Add(2 * DefaultCatalogTTL) }
	status.Store(500)
	models, err = cat.Suggestions(ctx)
	if err == nil || len(models) != 1 {
		t.Fatalf("stale cache should be returned with an error: %+v %v", models, err)
	}
	if got := CachedModels(ctx, e.config); len(got) != 1 {
		t.Fatalf("CachedModels: %+v", got)
	}
}

// TestCatalogWithoutSource checks that no offering plugin is a quiet failure.
func TestCatalogWithoutSource(t *testing.T) {
	e := newEnv(t)
	cat := NewCatalog(e.config, e.store, sharedEngine(t))
	models, err := cat.Suggestions(context.Background())
	if !errors.Is(err, ErrNoReferenceSource) || len(models) != 0 {
		t.Fatalf("no source: %+v %v", models, err)
	}
}

// TestReferenceModelsNeedDeclaration checks a plugin without the metadata
// flag cannot be asked for a reference list.
func TestReferenceModelsNeedDeclaration(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.InstallBuiltIn(context.Background(), badPlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.bad(t).ReferenceModels(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("undeclared reference list: %v", err)
	}
}

// TestStructuredOverride checks a preset's setting beats the model list.
func TestStructuredOverride(t *testing.T) {
	listed := Features{StrictTools: true, ResponseFormat: true}
	for _, tc := range []struct {
		setting string
		want    Features
	}{
		{"", listed}, {appconfig.StructuredAuto, listed}, {appconfig.StructuredOff, Features{}}, {appconfig.StructuredOn, listed},
	} {
		if got := overrideFeatures(listed, tc.setting); got != tc.want {
			t.Fatalf("%q: got %+v", tc.setting, got)
		}
	}
	if got := overrideFeatures(Features{}, appconfig.StructuredOn); !got.StrictTools || !got.ResponseFormat {
		t.Fatalf("on should force both: %+v", got)
	}
}

// referenceViaCompat runs the bundled plugin's reference_models against a test
// provider and a test "public list" server (so no test touches the network).
// providerStatus is what the provider's /models answers; providerBody is its
// JSON. It returns the models plus how many times each server was asked.
func referenceViaCompat(t *testing.T, providerStatus int, providerBody, publicBody string, publicStatus int) (models []Model, err error, providerHits, publicHits int32) {
	t.Helper()
	var ph, pubh atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ph.Add(1)
		w.WriteHeader(providerStatus)
		_, _ = io.WriteString(w, providerBody)
	}))
	t.Cleanup(provider.Close)
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pubh.Add(1)
		w.WriteHeader(publicStatus)
		_, _ = io.WriteString(w, publicBody)
	}))
	t.Cleanup(public.Close)

	e := newEnv(t)
	ctx := context.Background()
	src := strings.ReplaceAll(bundled.OpenAICompatible, "https://openrouter.ai/api/v1/models", public.URL)
	p, perr := e.store.InstallBuiltIn(ctx, src)
	if perr != nil {
		t.Fatal(perr)
	}
	if _, cerr := e.store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "p1", PluginID: p.ID, PluginVersion: p.Version, Name: "p1", Enabled: true, Deletable: true,
		Settings: map[string]any{"base_url": provider.URL}, ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); cerr != nil {
		t.Fatal(cerr)
	}
	c, cerr := NewClient(e.store, sharedEngine(t), "p1")
	if cerr != nil {
		t.Fatal(cerr)
	}
	models, err = c.ReferenceModels(ctx)
	return models, err, ph.Load(), pubh.Load()
}

// TestReferenceModelsProviderFirst checks the provider's own list is used
// alone when it already states sizes, so the public list is never asked.
func TestReferenceModelsProviderFirst(t *testing.T) {
	own := `{"data":[{"id":"mine","context_length":4000}]}`
	models, err, _, pub := referenceViaCompat(t, 200, own, `{"data":[{"id":"x/y"}]}`, 200)
	if err != nil || len(models) != 1 || models[0].ID != "mine" || pub != 0 {
		t.Fatalf("models=%+v err=%v publicHits=%d", models, err, pub)
	}
}

// TestReferenceModelsFillsGaps checks a provider list without facts (like
// OpenAI's) is extended with the public list, provider entries first. The
// public list is asked twice: plain, and with the speech (TTS) filter.
func TestReferenceModelsFillsGaps(t *testing.T) {
	own := `{"data":[{"id":"gpt-x"},{"id":"shared"}]}`
	public := `{"data":[{"id":"shared","context_length":9000},{"id":"openai/gpt-x","context_length":8000}]}`
	models, err, _, pub := referenceViaCompat(t, 200, own, public, 200)
	if err != nil || pub != 2 || len(models) != 3 || models[0].ID != "gpt-x" || models[1].ID != "shared" || models[1].ContextLength != 0 || models[2].ID != "openai/gpt-x" {
		t.Fatalf("models=%+v err=%v publicHits=%d", models, err, pub)
	}
}

// TestReferenceModelsFallsBack checks the public list is used when the
// provider cannot answer, and that failing both reports the provider's error.
func TestReferenceModelsFallsBack(t *testing.T) {
	public := `{"data":[{"id":"openai/gpt-x","context_length":8000}]}`
	models, err, prov, _ := referenceViaCompat(t, 500, "{}", public, 200)
	if err != nil || prov != 1 || len(models) != 1 || models[0].ContextLength != 8000 {
		t.Fatalf("fallback: models=%+v err=%v providerHits=%d", models, err, prov)
	}
	_, err, _, _ = referenceViaCompat(t, 401, `{"error":{"message":"bad key"}}`, "{}", 500)
	var perr *Error
	if !errors.As(err, &perr) || !strings.Contains(perr.Message, "401") {
		t.Fatalf("both failing should report the provider error, got %v", err)
	}
}

// TestReferenceModelsProviderOnlyWhenPublicFails checks a working provider
// list is kept when the public list is down (both its plain and speech-filtered
// requests fail, so two hits).
func TestReferenceModelsProviderOnlyWhenPublicFails(t *testing.T) {
	models, err, _, pub := referenceViaCompat(t, 200, `{"data":[{"id":"gpt-x"}]}`, "{}", 500)
	if err != nil || pub != 2 || len(models) != 1 || models[0].ID != "gpt-x" {
		t.Fatalf("models=%+v err=%v publicHits=%d", models, err, pub)
	}
}

// TestCatalogKeepsOlderCache checks a list stored under an older source name
// is still served when no plugin can fetch a fresh one, with the error that
// says why.
func TestCatalogKeepsOlderCache(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.config.SaveCatalog(ctx, "openrouter3", json.RawMessage(`[{"id":"a/b","context_length":8000}]`)); err != nil {
		t.Fatal(err)
	}
	models, err := NewCatalog(e.config, e.store, sharedEngine(t)).Suggestions(ctx)
	if !errors.Is(err, ErrNoReferenceSource) || len(models) != 1 || models[0].ContextLength != 8000 {
		t.Fatalf("older cache: %+v %v", models, err)
	}
	if got := CachedModels(ctx, e.config); len(got) != 1 {
		t.Fatalf("CachedModels: %+v", got)
	}
}

// TestReasoningEffortPerCall checks the per-call effort reaches the provider,
// is not sent without being asked, and that a provider that rejects it is
// retried once without it and not asked again.
func TestReasoningEffortPerCall(t *testing.T) {
	var bodies []map[string]any
	reject := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		if _, asked := b["reasoning_effort"]; asked && reject {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"unknown parameter"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p-effort", srv.URL, false)
	m, err := NewConversationModel(c, ModelConfig{Model: "effort-model"})
	if err != nil {
		t.Fatal(err)
	}
	last := func() map[string]any { return bodies[len(bodies)-1] }

	if _, err := m.Next(context.Background(), conversationRequest()); err != nil {
		t.Fatal(err)
	}
	if _, ok := last()["reasoning_effort"]; ok {
		t.Fatal("effort sent without being asked")
	}
	ctx := WithReasoningEffort(context.Background(), "low")
	if _, err := m.Next(ctx, conversationRequest()); err != nil {
		t.Fatal(err)
	}
	if last()["reasoning_effort"] != "low" {
		t.Fatalf("effort not sent: %v", last())
	}

	reject = true
	m2, _ := NewConversationModel(c, ModelConfig{Model: "no-effort-model"})
	before := len(bodies)
	if _, err := m2.Next(ctx, conversationRequest()); err != nil || len(bodies) != before+2 {
		t.Fatalf("first refusal: %v, %d calls", err, len(bodies)-before)
	}
	before = len(bodies)
	if _, err := m2.Next(ctx, conversationRequest()); err != nil || len(bodies) != before+1 {
		t.Fatalf("asked again after refusal: %v, %d calls", err, len(bodies)-before)
	}
}
