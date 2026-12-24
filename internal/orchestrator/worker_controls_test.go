// Tests for worker model selection, spawn limits, worker logs and skill loading.
package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"falco/internal/appconfig"
	"falco/internal/inbox"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/workers"
)

// fakeCatalog is an in-memory worker model list.
type fakeCatalog []appconfig.WorkerModel

// AvailableWorkerModels returns the configured entries.
func (c fakeCatalog) AvailableWorkerModels(context.Context) ([]appconfig.WorkerModel, error) {
	return c, nil
}

// ResolveWorkerModel finds a name, or the first entry for an empty name.
func (c fakeCatalog) ResolveWorkerModel(_ context.Context, name string) (appconfig.WorkerModel, error) {
	for i, m := range c {
		if name == "" && i == 0 || m.Name == name {
			return m, nil
		}
	}
	return appconfig.WorkerModel{}, appconfig.ErrNotFound
}

// optionFixture builds a gateway with options over a fresh database.
func optionFixture(t *testing.T, limits Limits, options ...GatewayOption) (*Gateway, *workers.Store, string) {
	t.Helper()
	_, run, ws, rs := setup(t,
		modelFunc(func(context.Context, runner.Request) (runner.Turn, error) { return runner.Turn{}, errors.New("unused") }),
		toolFunc(func(context.Context, string, string, []byte) (string, error) { return "", nil }),
		results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	gateway, err := New(context.Background(), ws, rs, run, limits, options...)
	if err != nil {
		t.Fatal(err)
	}
	path, err := ws.DatabasePath(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return gateway, ws, path
}

// TestSpawnModelSelectionAndLimits checks names, defaults, ceilings and notification.
func TestSpawnModelSelectionAndLimits(t *testing.T) {
	ctx := context.Background()
	catalog := fakeCatalog{
		{Name: "fast", Model: "m1", Capabilities: []string{"text"}},
		{Name: "painter", Model: "m2", Capabilities: []string{"image"}},
		{Name: "deep", Model: "m3", Capabilities: []string{"text"}},
	}
	var notified atomic.Int32
	maxCalls := 30
	gateway, _, _ := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600},
		WithWorkerModels(catalog), WithSpawnNotify(func() { notified.Add(1) }),
		WithLimitsSource(func(context.Context) (Limits, error) {
			return Limits{MaxToolCalls: maxCalls, MaxSeconds: 900, DefaultToolCalls: 20, DefaultSeconds: 600}, nil
		}))
	// An empty model name is accepted: the resolver falls back to the worker
	// role at run time, so no preset is resolved here.
	def := workers.Definition{Goal: "g"}
	w, err := gateway.Spawn(ctx, def)
	if err != nil || w.Definition.Model != "" || w.Definition.MaxToolCalls != 20 || w.Definition.MaxSeconds != 600 {
		t.Fatalf("defaults: %+v %v", w.Definition, err)
	}
	def.Model, def.MaxToolCalls = "deep", 25
	if w, err = gateway.Spawn(ctx, def); err != nil || w.Definition.Model != "deep" || w.Definition.MaxToolCalls != 25 {
		t.Fatalf("named: %+v %v", w.Definition, err)
	}
	// A limit below the default is raised to it, so workers are not starved.
	def.MaxToolCalls = 5
	if w, err = gateway.Spawn(ctx, def); err != nil || w.Definition.MaxToolCalls != 20 {
		t.Fatalf("floor: %+v %v", w.Definition, err)
	}
	def.MaxToolCalls = 25
	// Lowered maximums apply to the next spawn without a restart.
	maxCalls = 22
	if _, err = gateway.Spawn(ctx, def); err == nil {
		t.Fatal("limit above the new maximum accepted")
	}
	for _, name := range []string{"missing", "painter"} {
		def = workers.Definition{Goal: "g", Model: name}
		if _, err = gateway.Spawn(ctx, def); !errors.Is(err, errRejected) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if notified.Load() != 3 {
		t.Fatalf("notified %d times", notified.Load())
	}
	infos, err := gateway.WorkerModels(ctx)
	if err != nil || len(infos) != 3 || infos[0].Default || infos[1].Capabilities[0] != "image" {
		t.Fatalf("models: %+v %v", infos, err)
	}
}

// TestSpawnWithoutCatalogAllowsEmptyModel checks that an empty model name is
// accepted even without a catalog: the resolver falls back to the worker role.
func TestSpawnWithoutCatalogAllowsEmptyModel(t *testing.T) {
	gateway, _, _ := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600})
	if _, err := gateway.Spawn(context.Background(), workers.Definition{Goal: "g"}); err != nil {
		t.Fatalf("empty model refused: %v", err)
	}
	if _, err := gateway.Spawn(context.Background(), workers.Definition{Goal: "g", Model: "x"}); err != nil {
		t.Fatal(err)
	}
}

// TestLogsAndInspect checks bounded, redacted, pageable logs and inspection events.
func TestLogsAndInspect(t *testing.T) {
	ctx := context.Background()
	redactor, err := redact.New([]string{"s3cret-value"})
	if err != nil {
		t.Fatal(err)
	}
	gateway, ws, _ := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600},
		WithLogRedactor(func() *redact.Redactor { return redactor }))
	w, err := gateway.Spawn(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 2000)
	for _, d := range []string{"token s3cret-value here", long, "three"} {
		if err := ws.AppendCallLog(ctx, w.ID, workers.LogToolCall, "search", d); err != nil {
			t.Fatal(err)
		}
	}
	page, err := gateway.Logs(ctx, w.ID, 0, 2)
	if err != nil || len(page.Entries) != 2 || !page.More || page.Status != workers.Queued {
		t.Fatalf("page: %+v %v", page, err)
	}
	if strings.Contains(page.Entries[0].Detail, "s3cret-value") || !strings.Contains(page.Entries[0].Detail, redact.Marker) {
		t.Fatalf("not redacted: %q", page.Entries[0].Detail)
	}
	if !page.Entries[1].DetailTruncated || len(page.Entries[1].Detail) > maxLogDetailBytes {
		t.Fatalf("not bounded: %d", len(page.Entries[1].Detail))
	}
	next, err := gateway.Logs(ctx, w.ID, page.NextAfterID, 2)
	if err != nil || len(next.Entries) != 1 || next.More || next.Entries[0].Detail != "three" {
		t.Fatalf("next: %+v %v", next, err)
	}
	for _, bad := range []int{0, maxLogEntries + 1} {
		if _, err := gateway.Logs(ctx, w.ID, 0, bad); err == nil {
			t.Fatalf("limit %d accepted", bad)
		}
	}
	if _, err := gateway.Logs(ctx, "missing", 0, 1); !errors.Is(err, workers.ErrNotFound) {
		t.Fatalf("missing worker: %v", err)
	}
	view, err := gateway.Inspect(ctx, w.ID)
	if err != nil || view.Worker.Definition.Instructions == "" || len(view.Events) == 0 {
		t.Fatalf("inspect: %+v %v", view, err)
	}
}

// loopWithOptions opens a loop over the fixture database with the given options.
func loopWithOptions(t *testing.T, gateway *Gateway, path string, model ConversationModel, options ...LoopOption) (*Loop, *sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	loop, err := NewLoop(ctx, db, gateway, model, loopConfig(), options...)
	if err != nil {
		t.Fatal(err)
	}
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return loop, db, id
}

// TestLoopToolsAndSkills checks the model sees worker models, logs and only allowed skills.
func TestLoopToolsAndSkills(t *testing.T) {
	ctx := context.Background()
	catalog := fakeCatalog{{Name: "fast", Model: "m1", Capabilities: []string{"text"}}}
	gateway, _, path := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600}, WithWorkerModels(catalog))
	store, err := skills.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SeedBundle(ctx, []skills.CoreSkill{
		{ID: "workers", Version: "1", Text: "Use spawn for slow work."},
		{ID: "exa-search", Version: "1", Text: "External tool skill."},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPreferences(ctx, "workers", "Be brief."); err != nil {
		t.Fatal(err)
	}
	var seen []ToolDescriptor
	calls := 0
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		switch calls {
		case 1:
			seen = req.Tools
			return ConversationTurn{Call: &ConversationCall{Name: "load_skill", Arguments: []byte(`{"skill_id":"workers"}`)}}, nil
		case 2:
			return ConversationTurn{Call: &ConversationCall{Name: "load_skill", Arguments: []byte(`{"skill_id":"exa-search"}`)}}, nil
		}
		// The unbound skill came back as a plain JSON error tool result.
		last := req.Messages[len(req.Messages)-1]
		if last.Kind != "tool" || last.Name != "load_skill" ||
			!strings.Contains(last.Content, `"error"`) || !strings.Contains(last.Content, "exa-search") {
			t.Fatalf("model did not see the error feedback: %#v", last)
		}
		return ConversationTurn{Answer: "done"}, nil
	})
	loop, _, id := loopWithOptions(t, gateway, path, model, WithSkills(store, map[string]string{"workers": "spawn"}))
	// An unbound skill is recoverable feedback: the run continues to its answer.
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "done" {
		t.Fatalf("run: %q, %v", answer, err)
	}
	var skillDesc string
	var haveLogs, haveProfiles bool
	for _, tool := range seen {
		switch tool.Name {
		case "worker_profiles":
			haveProfiles = true
		case "load_skill":
			skillDesc = tool.Description
		case "logs":
			haveLogs = true
		}
	}
	if !haveProfiles || !strings.Contains(skillDesc, "workers") ||
		strings.Contains(skillDesc, "exa-search") || !haveLogs {
		t.Fatalf("descriptors: profiles=%v / %q logs=%v", haveProfiles, skillDesc, haveLogs)
	}
	profiles, _, err := loop.dispatch(ctx, "worker_profiles", []byte(`{}`))
	if err != nil || !strings.Contains(profiles, "fast") || !strings.Contains(profiles, "text") {
		t.Fatalf("worker_profiles: %s %v", profiles, err)
	}
	out, _, err := loop.dispatch(ctx, "load_skill", []byte(`{"skill_id":"workers"}`))
	if err != nil || !strings.Contains(out, "Use spawn for slow work.") || !strings.Contains(out, "Be brief.") {
		t.Fatalf("load: %s %v", out, err)
	}
}

// TestSkillsConfigurationRejectsExternalTools checks that only internal tools
// can be bound: entries for anything else are ignored and load_skill stays off.
func TestSkillsConfigurationRejectsExternalTools(t *testing.T) {
	ctx := context.Background()
	gateway, _, path := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600})
	store, err := skills.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "x"}, nil
	})
	for _, tool := range []string{"mcp_search", "load_skill", ""} {
		// An entry that is not an internal tool is ignored, not an error:
		// with nothing valid left, load_skill is neither listed nor callable.
		loop, err := NewLoop(ctx, db, gateway, model, loopConfig(), WithSkills(store, map[string]string{"s": tool}))
		if err != nil {
			t.Fatalf("tool %q: %v", tool, err)
		}
		if loop.skills != nil || loop.skillTools != nil {
			t.Fatalf("tool %q enabled skills", tool)
		}
		tools, terr := loop.tools(ctx)
		if terr != nil {
			t.Fatal(terr)
		}
		for _, descriptor := range tools {
			if descriptor.Name == "load_skill" {
				t.Fatalf("tool %q: load_skill offered", tool)
			}
		}
		if _, _, derr := loop.dispatch(ctx, "load_skill", []byte(`{"skill_id":"s"}`)); derr == nil {
			t.Fatalf("tool %q: load_skill ran", tool)
		}
	}
	// Without skills configured the tool is neither listed nor callable.
	loop, err := NewLoop(ctx, db, gateway, model, loopConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loop.dispatch(ctx, "load_skill", []byte(`{"skill_id":"s"}`)); err == nil {
		t.Fatal("load_skill ran without configuration")
	}
}

// TestPendingConversations checks pending detection for the waker.
func TestPendingConversations(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	if has, err := loop.HasPending(ctx, id); err != nil || has {
		t.Fatalf("empty: %v %v", has, err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hello"); err != nil {
		t.Fatal(err)
	}
	ids, err := loop.PendingConversations(ctx)
	if has, _ := loop.HasPending(ctx, id); err != nil || !has || len(ids) != 1 || ids[0] != id {
		t.Fatalf("pending: %v %v", ids, err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ids, _ := loop.PendingConversations(ctx); len(ids) != 0 {
		t.Fatalf("still pending: %v", ids)
	}
}

// TestWorkerOrigin checks the conversation lookup used to wake idle conversations.
func TestWorkerOrigin(t *testing.T) {
	ctx := context.Background()
	loop, _, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	ws := loop.gateway.workers
	linked, err := ws.CreateForConversation(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := ws.Create(ctx, definition())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ws.Origin(ctx, linked.ID); err != nil || got != id {
		t.Fatalf("linked: %q %v", got, err)
	}
	if got, err := ws.Origin(ctx, plain.ID); err != nil || got != "" {
		t.Fatalf("plain: %q %v", got, err)
	}
}

// TestSpawnOneShotModel checks that a one-shot worker model refuses tools,
// accepts a tool-free task, and is described to the agent with its note.
func TestSpawnOneShotModel(t *testing.T) {
	ctx := context.Background()
	catalog := fakeCatalog{{Name: "search", Model: "m", Capabilities: []string{"text"}, Mode: appconfig.ModeOneShot, Notes: "Searches the web itself."}}
	gateway, _, _ := optionFixture(t, Limits{MaxToolCalls: 20, MaxSeconds: 600}, WithWorkerModels(catalog))
	if _, err := gateway.Spawn(ctx, workers.Definition{Goal: "g", Model: "search", Tools: []string{"fetch"}}); !errors.Is(err, errRejected) {
		t.Fatalf("tools accepted for a one-shot model: %v", err)
	}
	if _, err := gateway.Spawn(ctx, workers.Definition{Goal: "g", Model: "search"}); err != nil {
		t.Fatalf("tool-free task refused: %v", err)
	}
	infos, err := gateway.WorkerModels(ctx)
	if err != nil || len(infos) != 1 || !infos[0].OneShot || infos[0].Notes != "Searches the web itself." {
		t.Fatalf("models: %+v %v", infos, err)
	}
}
